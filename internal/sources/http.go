package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// httpConnector reads REST (JSON) and OData v3/v4 collections with server-driven
// pagination, bounded retries (GET only, idempotent; Retry-After honoured), delta links
// (OData v4, and REST deltaLink/delta_link URLs) and explicit gaps for pages that cannot be read. It authenticates with a
// bearer token, HTTP Basic or OAuth2 client credentials (spec.auth).
type httpConnector struct {
	spec   domain.SourceSpec
	env    Env
	secret string // resolved secretRef: token, user:password or client_id:client_secret
	token  string // bearer token in use (oauth2: fetched from the token URL)
	// started is set after the first ReadPage: a new read (connector instance) re-reads
	// collections that an earlier read finished (or follows their delta link) and restarts
	// collections an earlier read could not finish, instead of skipping them forever.
	started bool
	// delta records, per entity set, whether this read follows a delta link or token.
	delta map[string]bool
	// tokens holds, per entity set, the opaque delta token the first request of this read
	// sends back (spec.delta); it is consumed by that request.
	tokens map[string]string
}

var (
	deltaTokenFieldRe = regexp.MustCompile(`^[A-Za-z_@][A-Za-z0-9_.@-]{0,63}$`)
	deltaQueryParamRe = regexp.MustCompile(`^[A-Za-z0-9$_][A-Za-z0-9_.$-]{0,63}$`)
	deltaHeaderRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
)

// reservedDeltaHeaders are request headers a delta token may never be sent in: they carry
// credentials, routing or the protocol of the read itself.
var reservedDeltaHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true, "host": true, "accept": true,
	"content-type": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"te": true, "upgrade": true, "prefer": true, "odata-maxversion": true, "odata-version": true,
	"x-forwarded-for": true, "x-forwarded-host": true, "forwarded": true,
}

// maxDeltaToken bounds the opaque token kept in a checkpoint and sent back.
const maxDeltaToken = 4096

// DeltaProblem returns why spec.delta is not usable, or "" (also when it is absent).
func DeltaProblem(spec domain.SourceSpec) string {
	d := spec.Delta
	if d == nil {
		return ""
	}
	if spec.Adapter != "rest-v1" {
		return "delta applies to rest-v1 only (OData follows @odata.deltaLink)"
	}
	if (d.QueryParam == "") == (d.Header == "") {
		return "delta needs exactly one of queryParam or header"
	}
	if d.TokenField != "" && !deltaTokenFieldRe.MatchString(d.TokenField) {
		return "delta.tokenField is not a valid field name"
	}
	if d.QueryParam != "" && !deltaQueryParamRe.MatchString(d.QueryParam) {
		return "delta.queryParam is not a valid query parameter name"
	}
	if d.Header != "" && (!deltaHeaderRe.MatchString(d.Header) || reservedDeltaHeaders[strings.ToLower(d.Header)]) {
		return fmt.Sprintf("delta.header %q is not allowed (a plain header name that carries no credentials or protocol)", d.Header)
	}
	return ""
}

func (c *httpConnector) tokenField() string {
	if c.spec.Delta != nil && c.spec.Delta.TokenField != "" {
		return c.spec.Delta.TokenField
	}
	return "delta_token"
}

// withToken returns the request URL and headers that send tok back as spec.delta declares.
func (c *httpConnector) withToken(u, tok string) (string, http.Header) {
	d := c.spec.Delta
	if d.Header != "" {
		return u, http.Header{http.CanonicalHeaderKey(d.Header): {tok}}
	}
	pu, err := url.Parse(u)
	if err != nil {
		return u, nil
	}
	q := pu.Query()
	q.Set(d.QueryParam, tok)
	pu.RawQuery = q.Encode()
	return pu.String(), nil
}

func newHTTPConnector(spec domain.SourceSpec, env Env) (*httpConnector, error) {
	u, err := url.Parse(spec.Location)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("location must be an http(s) URL of an approved read endpoint")
	}
	if !hostAllowed(u.Host, env.AllowHosts) {
		return nil, fmt.Errorf("host %q is not in the approved egress allowlist", u.Host)
	}
	secret, err := env.Secrets.Resolve(spec.SecretRef)
	if err != nil {
		return nil, err
	}
	if p := DeltaProblem(spec); p != "" {
		return nil, errors.New(p)
	}
	c := &httpConnector{spec: spec, env: env, secret: secret, delta: map[string]bool{}, tokens: map[string]string{}}
	switch c.authType() {
	case "bearer":
		c.token = secret
	case "basic", "oauth2-client-credentials":
		if !strings.Contains(secret, ":") {
			return nil, fmt.Errorf("auth %s needs a secret of the form id:secret", c.authType())
		}
		if c.authType() == "oauth2-client-credentials" {
			tu, err := url.Parse(spec.Auth.TokenURL)
			if err != nil || !strings.EqualFold(tu.Scheme, u.Scheme) || tu.Host == "" {
				return nil, errors.New("auth tokenUrl must be an absolute URL with the scheme of the approved location")
			}
			if !hostAllowed(tu.Host, env.AllowHosts) {
				return nil, fmt.Errorf("token URL host %q is not in the approved egress allowlist", tu.Host)
			}
		}
	default:
		return nil, fmt.Errorf("unsupported auth type %q (bearer, basic, oauth2-client-credentials)", spec.Auth.Type)
	}
	return c, nil
}

func (c *httpConnector) authType() string {
	if c.spec.Auth == nil || c.spec.Auth.Type == "" {
		return "bearer"
	}
	return c.spec.Auth.Type
}

// redact removes every credential (secret, its parts, the current token) from a message.
func (c *httpConnector) redact(msg string) string {
	parts := []string{c.secret, c.token}
	if id, sec, ok := strings.Cut(c.secret, ":"); ok {
		parts = append(parts, id, sec)
	}
	for _, p := range parts {
		if len(p) >= 4 {
			msg = strings.ReplaceAll(msg, p, "[REDACTED]")
		}
	}
	return msg
}

// fetchToken exchanges the client credentials for an access token (OAuth2 client
// credentials grant, RFC 6749 §4.4). The token request is authentication, not a write to
// the source; the token is kept in memory only and never logged.
func (c *httpConnector) fetchToken(ctx context.Context) error {
	id, sec, _ := strings.Cut(c.secret, ":")
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(c.spec.Auth.Scopes) > 0 {
		form.Set("scope", strings.Join(c.spec.Auth.Scopes, " "))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.spec.Auth.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("token request could not be built")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(sec))
	resp, err := c.env.HTTP.Do(req)
	if err != nil {
		return errors.New("token request failed: " + c.redact(err.Error()))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != 200 {
		return fmt.Errorf("token request refused (status %d)", resp.StatusCode)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(b, &tok) != nil || tok.AccessToken == "" {
		return errors.New("token response without access_token")
	}
	c.token = tok.AccessToken
	return nil
}

func (c *httpConnector) authorize(ctx context.Context, req *http.Request) error {
	switch c.authType() {
	case "basic":
		user, pass, _ := strings.Cut(c.secret, ":")
		req.SetBasicAuth(user, pass)
	case "oauth2-client-credentials":
		if c.token == "" {
			if err := c.fetchToken(ctx); err != nil {
				return err
			}
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
	default:
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
	}
	return nil
}

func hostAllowed(host string, allow []string) bool {
	h := strings.ToLower(host)
	return slices.ContainsFunc(allow, func(a string) bool { return strings.EqualFold(a, h) || a == "*" })
}

// collectionURL is the approved location with the entity set appended to its path; a query
// the location carries (e.g. $filter) is kept.
func (c *httpConnector) collectionURL(entitySet string) string {
	u, err := url.Parse(c.spec.Location)
	if err != nil {
		return c.spec.Location
	}
	if entitySet != "" {
		u.Path = strings.TrimRight(u.Path, "/") + "/" + entitySet
		u.RawPath = ""
	}
	return u.String()
}

// retryAfter parses a Retry-After header (seconds or HTTP date), capped at 60 s.
func retryAfter(h string, now time.Time) time.Duration {
	if h == "" {
		return 0
	}
	var d time.Duration
	if n, err := strconv.Atoi(strings.TrimSpace(h)); err == nil {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(h); err == nil {
		d = t.Sub(now)
	}
	return min(max(d, 0), time.Minute)
}

// get issues a GET with bounded retries. pageSize > 0 asks an OData service for server-driven
// pages of that size (Prefer: odata.maxpagesize); $top is never sent, it caps the total.
func (c *httpConnector) get(ctx context.Context, u string, pageSize int) ([]byte, int, error) {
	return c.getWith(ctx, u, pageSize, nil)
}

// getWith is get with extra request headers (the delta token header).
func (c *httpConnector) getWith(ctx context.Context, u string, pageSize int, hdr http.Header) ([]byte, int, error) {
	pu, err := url.Parse(u)
	if err != nil || !hostAllowed(pu.Host, c.env.AllowHosts) {
		return nil, 0, fmt.Errorf("next link host not allowed")
	}
	// A next link keeps the scheme of the approved location: https never drops to http, so
	// credentials are never sent in clear.
	if base, err := url.Parse(c.spec.Location); err != nil || !strings.EqualFold(pu.Scheme, base.Scheme) {
		return nil, 0, fmt.Errorf("next link scheme %q differs from the approved location", pu.Scheme)
	}
	var lastErr error
	var status int
	var wait time.Duration
	refreshed := false
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<attempt)*100*time.Millisecond + time.Duration(rand.IntN(100))*time.Millisecond
			if wait > 0 {
				backoff = wait
			}
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-time.After(backoff):
			}
		}
		wait = 0
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		req.Header.Set("Accept", "application/json")
		for k, v := range hdr {
			req.Header[k] = v
		}
		if c.spec.Adapter != "rest-v1" {
			req.Header.Set("OData-MaxVersion", "4.0")
			if pageSize > 0 {
				req.Header.Set("Prefer", "odata.maxpagesize="+strconv.Itoa(pageSize))
			}
		}
		if err := c.authorize(ctx, req); err != nil {
			return nil, 0, err
		}
		resp, err := c.env.HTTP.Do(req)
		if err != nil {
			lastErr = errors.New("request failed: " + c.redact(err.Error()))
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBytes(c.spec)))
		resp.Body.Close()
		status = resp.StatusCode
		if resp.StatusCode == 401 && c.authType() == "oauth2-client-credentials" && !refreshed {
			// Expired or revoked token: fetch a new one once.
			refreshed, c.token = true, ""
			attempt--
			continue
		}
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
			wait = retryAfter(resp.Header.Get("Retry-After"), time.Now())
			continue
		}
		if resp.StatusCode != 200 {
			return nil, status, fmt.Errorf("status %d", resp.StatusCode)
		}
		return b, status, nil
	}
	return nil, status, lastErr
}

type collectionPage struct {
	items   []map[string]any
	removed []bool   // per item: a deleted-entity entry of a delta response
	raws    [][]byte // per item: the raw JSON of an element that is not an object (item nil)
	next    string
	delta   string
	// token: delta is an opaque token (rest-v1), not a link
	token     bool
	totalHint int
}

func (c *httpConnector) parse(b []byte) (collectionPage, error) {
	doc, err := decodeStrictObject(b)
	if err != nil {
		return collectionPage{}, fmt.Errorf("malformed JSON page: %v", err)
	}
	var p collectionPage
	var arr []any
	// collection names the member that must hold the page's items: a 200 response without
	// it (an error document from a proxy, an empty object) is not an empty collection.
	collection, found := "", false
	switch c.spec.Adapter {
	case "odata-v4":
		collection = "value"
		arr, found = doc["value"].([]any)
		p.next, _ = doc["@odata.nextLink"].(string)
		p.delta, _ = doc["@odata.deltaLink"].(string)
		if n, ok := doc["@odata.count"].(json.Number); ok {
			v, _ := n.Int64()
			p.totalHint = int(v)
		}
	case "odata-v3":
		if d, ok := doc["d"].(map[string]any); ok {
			collection = "d.results"
			arr, found = d["results"].([]any)
			p.next, _ = d["__next"].(string)
		} else {
			collection = "value"
			arr, found = doc["value"].([]any)
			p.next, _ = doc["odata.nextLink"].(string)
		}
	default:
		collection = "items, data, results or value"
		for _, k := range []string{"items", "data", "results", "value"} {
			if a, ok := doc[k].([]any); ok {
				arr, found = a, true
				break
			}
		}
		for _, k := range []string{"next", "nextLink", "next_page_url"} {
			if s, ok := doc[k].(string); ok {
				p.next = s
			}
		}
		if s, ok := doc[c.tokenField()].(string); ok && s != "" && len(s) <= maxDeltaToken && !strings.ContainsAny(s, "\r\n") {
			p.delta, p.token = s, true
		}
		// A delta link (a URL, not a bare token) is followed by the next read.
		for _, k := range []string{"deltaLink", "delta_link", "@odata.deltaLink"} {
			if s, ok := doc[k].(string); ok && s != "" {
				p.delta, p.token = s, false
			}
		}
	}
	if !found {
		return collectionPage{}, fmt.Errorf("malformed collection page: no %s array", collection)
	}
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			// Not an entity: kept as a reject of this position, never silently dropped.
			raw, _ := json.Marshal(it)
			p.items = append(p.items, nil)
			p.removed = append(p.removed, false)
			p.raws = append(p.raws, raw)
			continue
		}
		{
			delete(m, "__metadata")
			_, r1 := m["@removed"]       // OData 4.01 JSON
			_, r2 := m["@odata.removed"] // OData 4.0 JSON
			ctxURL, _ := m["@odata.context"].(string)
			deletedEntity := strings.HasSuffix(ctxURL, "$deletedEntity") // OData 4.0 JSON: {id, reason} only
			removed := r1 || r2 || deletedEntity
			for k := range m {
				if strings.HasPrefix(k, "@odata.") || (removed && strings.HasPrefix(k, "@")) {
					delete(m, k)
				}
			}
			if deletedEntity {
				delete(m, "id")
				delete(m, "reason")
			}
			p.items = append(p.items, m)
			p.removed = append(p.removed, removed)
			p.raws = append(p.raws, nil)
		}
	}
	return p, nil
}

func (c *httpConnector) sets() []string {
	if len(c.spec.Scope.EntitySets) > 0 {
		return c.spec.Scope.EntitySets
	}
	return []string{""}
}

// isLink reports whether a REST delta value is a link (absolute, or relative to the root or
// the current URL's query) rather than an opaque token, which cannot be followed safely.
func isLink(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "?")
}

func resolveNext(base, next string) string {
	if strings.HasPrefix(next, "http://") || strings.HasPrefix(next, "https://") {
		return next
	}
	b, err := url.Parse(base)
	if err != nil {
		return next
	}
	r, err := b.Parse(next)
	if err != nil {
		return next
	}
	return r.String()
}

func (c *httpConnector) Discover(ctx context.Context) (Discovery, error) {
	d := Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: EntityTypes(c.spec), Partitions: c.sets()}
	set := c.sets()[0]
	b, _, err := c.get(ctx, c.collectionURL(set), 0)
	if err != nil {
		return d, err
	}
	p, err := c.parse(b)
	if err != nil {
		return d, err
	}
	seen := map[string]bool{}
	for _, it := range p.items {
		f, err := flattenStrict(it)
		if it == nil || err != nil {
			continue
		}
		for k := range f {
			if !seen[k] {
				seen[k] = true
				d.Fields = append(d.Fields, k)
			}
		}
	}
	d.Sample = len(p.items)
	d.PIIPreview = piiPreview(c.spec, d.Fields)
	for _, s := range c.sets() {
		d.ReadScopes = append(d.ReadScopes, "GET "+c.collectionURL(s))
	}
	return d, nil
}

// ReadPage reads one page per entity set. Cursor values are the next URL, "done:<delta
// link>" or "done:token:<opaque token>" for a finished collection, or "gap:<url>" for a page
// that could not be read. A new read follows a collection's OData v4 or REST delta link
// (falling back to a full re-read when the link has expired), sends a REST source's opaque
// delta token back as spec.delta declares (410 Gone: full re-read; another 4xx refusal: a
// gap) and restarts a collection whose earlier read ended in a gap.
// Completeness is "declared-complete" only with an approved owner declaration
// (spec.completeness); a paginated API without one is heuristic (§8.1).
func (c *httpConnector) ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error) {
	declared := "heuristic"
	if c.spec.Completeness == "declared-complete" {
		declared = "declared-complete"
	}
	pg := Page{Next: map[string]string{}, Completeness: declared, Method: "api-pagination", Boundary: map[string]string{}}
	pg.Done = true
	now := c.env.Now()
	first := !c.started
	c.started = true
	pg.Fresh = first
	pageSize := 0
	if limit > 0 && c.spec.Adapter != "rest-v1" {
		pageSize = limit
	}
	// A read whose every collection failed at its first request read nothing: that is a
	// failed read (infrastructure or configuration), not a gap in the data.
	attempted, failed, failCode, failMsg := 0, 0, "", ""
	for _, set := range c.sets() {
		part := "set:" + set
		cur := cursor[part]
		if first {
			c.delta[set] = false
			switch {
			case strings.HasPrefix(cur, "gap:"):
				cur = "" // the collection an earlier read could not finish is read again in full
			case strings.HasPrefix(cur, "done:"):
				d := strings.TrimPrefix(cur, "done:")
				cur = ""
				tok, isToken := strings.CutPrefix(d, "token:")
				switch {
				case d == "":
				case !isToken && (c.spec.Adapter == "odata-v4" || (c.spec.Adapter == "rest-v1" && isLink(d))):
					cur, c.delta[set] = resolveNext(c.collectionURL(set), d), true
				case c.spec.Adapter == "rest-v1" && c.spec.Delta != nil && tok != "":
					// An opaque token (a legacy checkpoint stores it without the prefix) is sent
					// back as spec.delta declares; the server answers with the changes since.
					c.tokens[set], c.delta[set] = tok, true
				}
			}
		}
		fromStart := cur == ""
		if strings.HasPrefix(cur, "done:") || strings.HasPrefix(cur, "gap:") {
			pg.Next[part] = cur
			if strings.HasPrefix(cur, "gap:") {
				pg.Completeness = "partial"
			}
			continue
		}
		u := cur
		if u == "" {
			u = c.collectionURL(set)
		}
		if first {
			attempted++
		}
		tok := c.tokens[set]
		delete(c.tokens, set)
		var b []byte
		var status int
		var err error
		if tok != "" {
			fromStart = false // a delta read, not a snapshot from the beginning
			reqURL, hdr := c.withToken(u, tok)
			b, status, err = c.getWith(ctx, reqURL, pageSize, hdr)
			if err != nil {
				// The token never appears in gaps or errors: it is replaced by a marker.
				err = errors.New(strings.NewReplacer(reqURL, u, url.QueryEscape(tok), "[delta-token]", tok, "[delta-token]").Replace(err.Error()))
			}
			switch {
			case err != nil && status == http.StatusGone:
				// The token expired: the server can no longer say what changed since, so the
				// collection is read again in full (a new snapshot, not a delta).
				c.delta[set] = false
				fromStart = true
				pg.Boundary["delta-reset:"+set] = "delta token expired (status 410): collection re-read in full"
				b, status, err = c.get(ctx, u, pageSize)
			case err != nil && status >= 400 && status < 500 && status != 401 && status != 403 && status != 429:
				// The server refused the token: the changes since the previous read are unknown.
				// That is a gap in the data, not a failed read; the next read re-reads the
				// collection in full and closes it.
				attempted--
				pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: part, From: u, To: "",
					Reason: fmt.Sprintf("delta token refused (status %d): changes since the previous read are unknown; the next read re-reads the collection in full", status), DetectedAt: now})
				pg.Next[part] = "gap:" + u
				pg.Completeness = "partial"
				pg.Fresh = false
				continue
			}
		} else {
			b, status, err = c.get(ctx, u, pageSize)
		}
		if err != nil && tok == "" && first && c.delta[set] && status >= 400 && status < 500 && status != 401 && status != 403 && status != 429 {
			// Expired or unknown delta link: read the whole collection again.
			c.delta[set] = false
			u, fromStart = c.collectionURL(set), true
			b, status, err = c.get(ctx, u, pageSize)
		}
		// Fresh: every collection of this read starts at its beginning (not resumed, no delta).
		pg.Fresh = pg.Fresh && fromStart
		if err != nil {
			reason := fmt.Sprintf("page unreadable after retries (status %d): %v", status, c.redact(err.Error()))
			if first {
				failed++
				failCode, failMsg = httpStatusCode(status, err), reason
			}
			pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: part, From: u, To: "", Reason: reason, DetectedAt: now})
			pg.Next[part] = "gap:" + u
			pg.Completeness = "partial"
			continue
		}
		p, err := c.parse(b)
		if err != nil {
			pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: part, From: u, Reason: err.Error(), DetectedAt: now})
			pg.Next[part] = "gap:" + u
			pg.Completeness = "partial"
			continue
		}
		keys := c.spec.Keys[entityTypeOf(c.spec)]
		for i, it := range p.items {
			if it == nil {
				pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: "collection element is not a JSON object", RawDigest: digest(p.raws[i]), Partition: part, Raw: p.raws[i]})
				continue
			}
			f, ferr := flattenStrict(it)
			if ferr != nil {
				raw, _ := json.Marshal(it)
				pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: ferr.Error(), RawDigest: digest(raw), Partition: part, Raw: raw})
				continue
			}
			body, _ := json.Marshal(f)
			if p.removed[i] {
				// A deleted entity of a delta response is a deletion of the record with its
				// key; without the key properties (only @id) it cannot be mapped to a record.
				missing := len(keys) == 0
				for _, k := range keys {
					if f[k] == nil {
						missing = true
					}
				}
				if missing {
					pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: "removed entity without its key properties (only @id): the deletion cannot be mapped to a record", RawDigest: digest(body), Partition: part})
					continue
				}
			}
			rec := buildRecordFor(c.spec, set, part, "", f, now)
			if p.removed[i] {
				rec.Op = sp("DELETE")
			}
			if rec.EventID == nil {
				// Position plus content: an unchanged item re-read later is a duplicate, a
				// changed one is a new observation (not a conflicting redelivery).
				rec.EventID = sp(fmt.Sprintf("%s:%s:%d:%s", part, digest([]byte(u))[7:19], i, digest(body)[7:19]))
			}
			pg.Records = append(pg.Records, rec)
		}
		if p.next != "" {
			pg.Next[part] = resolveNext(u, p.next)
			pg.Done = false
		} else {
			pg.Next[part] = "done:" + p.delta
			if p.token {
				pg.Next[part] = "done:token:" + p.delta
			}
			if p.delta != "" {
				pg.Boundary["delta:"+set] = p.delta
			}
		}
	}
	if attempted > 0 && failed == attempted {
		return Page{}, &ReadError{Code: failCode, Msg: "source unreadable: " + failMsg}
	}
	if len(c.delta) > 0 && !slices.Contains(slices.Collect(maps.Values(c.delta)), false) {
		pg.Method = "api-delta"
	}
	return pg, nil
}

func (c *httpConnector) Close() error { return nil }
