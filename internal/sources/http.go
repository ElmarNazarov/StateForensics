package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// httpConnector reads REST (JSON) and OData v3/v4 collections with scoped pagination,
// bounded retries (GET only, idempotent), and explicit gaps for pages that cannot be read.
type httpConnector struct {
	spec     domain.SourceSpec
	env      Env
	token    string
	tokenRef string
	// started is set after the first ReadPage: a new read (connector instance) re-reads
	// collections that an earlier read finished instead of skipping them forever.
	started bool
}

func newHTTPConnector(spec domain.SourceSpec, env Env) (*httpConnector, error) {
	u, err := url.Parse(spec.Location)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("location must be an http(s) URL of an approved read endpoint")
	}
	if !hostAllowed(u.Host, env.AllowHosts) {
		return nil, fmt.Errorf("host %q is not in the approved egress allowlist", u.Host)
	}
	tok, err := env.Secrets.Resolve(spec.SecretRef)
	if err != nil {
		return nil, err
	}
	return &httpConnector{spec: spec, env: env, token: tok, tokenRef: spec.SecretRef}, nil
}

func hostAllowed(host string, allow []string) bool {
	h := strings.ToLower(host)
	return slices.ContainsFunc(allow, func(a string) bool { return strings.EqualFold(a, h) || a == "*" })
}

func (c *httpConnector) collectionURL(entitySet string) string {
	base := strings.TrimRight(c.spec.Location, "/")
	if entitySet != "" {
		base += "/" + url.PathEscape(entitySet)
	}
	return base
}

func (c *httpConnector) get(ctx context.Context, u string) ([]byte, int, error) {
	pu, err := url.Parse(u)
	if err != nil || !hostAllowed(pu.Host, c.env.AllowHosts) {
		return nil, 0, fmt.Errorf("next link host not allowed")
	}
	// A next link keeps the scheme of the approved location: https never drops to http, so
	// the bearer token is never sent in clear.
	if base, err := url.Parse(c.spec.Location); err != nil || !strings.EqualFold(pu.Scheme, base.Scheme) {
		return nil, 0, fmt.Errorf("next link scheme %q differs from the approved location", pu.Scheme)
	}
	var lastErr error
	var status int
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<attempt)*100*time.Millisecond + time.Duration(rand.IntN(100))*time.Millisecond
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-time.After(backoff):
			}
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		req.Header.Set("Accept", "application/json")
		if c.spec.Adapter != "rest-v1" {
			req.Header.Set("OData-MaxVersion", "4.0")
		}
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		resp, err := c.env.HTTP.Do(req)
		if err != nil {
			lastErr = errors.New("request failed: " + strings.ReplaceAll(err.Error(), c.token, "[REDACTED]"))
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBytes(c.spec)))
		resp.Body.Close()
		status = resp.StatusCode
		if resp.StatusCode == 429 || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("status %d", resp.StatusCode)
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
	items     []map[string]any
	next      string
	delta     string
	totalHint int
}

func (c *httpConnector) parse(b []byte) (collectionPage, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return collectionPage{}, fmt.Errorf("malformed JSON page")
	}
	var p collectionPage
	var arr []any
	switch c.spec.Adapter {
	case "odata-v4":
		arr, _ = doc["value"].([]any)
		p.next, _ = doc["@odata.nextLink"].(string)
		p.delta, _ = doc["@odata.deltaLink"].(string)
		if n, ok := doc["@odata.count"].(json.Number); ok {
			v, _ := n.Int64()
			p.totalHint = int(v)
		}
	case "odata-v3":
		if d, ok := doc["d"].(map[string]any); ok {
			arr, _ = d["results"].([]any)
			p.next, _ = d["__next"].(string)
		} else {
			arr, _ = doc["value"].([]any)
			p.next, _ = doc["odata.nextLink"].(string)
		}
	default:
		for _, k := range []string{"items", "data", "results", "value"} {
			if a, ok := doc[k].([]any); ok {
				arr = a
				break
			}
		}
		for _, k := range []string{"next", "nextLink", "next_page_url"} {
			if s, ok := doc[k].(string); ok {
				p.next = s
			}
		}
		if s, ok := doc["delta_token"].(string); ok {
			p.delta = s
		}
	}
	for _, it := range arr {
		if m, ok := it.(map[string]any); ok {
			delete(m, "__metadata")
			for k := range m {
				if strings.HasPrefix(k, "@odata.") {
					delete(m, k)
				}
			}
			p.items = append(p.items, m)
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
	d := Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: []string{entityTypeOf(c.spec)}, Partitions: c.sets()}
	set := c.sets()[0]
	b, _, err := c.get(ctx, c.collectionURL(set))
	if err != nil {
		return d, err
	}
	p, err := c.parse(b)
	if err != nil {
		return d, err
	}
	seen := map[string]bool{}
	for _, it := range p.items {
		f := map[string]*string{}
		flatten("", it, f)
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

// ReadPage reads one page per entity set. Cursor values are the next URL (or "done:<delta>").
// A page that cannot be read after retries yields an explicit gap and stops that partition.
func (c *httpConnector) ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error) {
	pg := Page{Next: map[string]string{}, Completeness: "declared-complete", Method: "api-pagination", Boundary: map[string]string{}}
	pg.Done = true
	now := c.env.Now()
	first := !c.started
	c.started = true
	pg.Fresh = first
	for _, set := range c.sets() {
		part := "set:" + set
		cur := cursor[part]
		if first && strings.HasPrefix(cur, "done:") {
			cur = "" // a finished collection is re-read from the start by a new read
		}
		if cur != "" {
			pg.Fresh = false
		}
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
			if limit > 0 && c.spec.Adapter != "rest-v1" {
				u += "?$top=" + strconv.Itoa(limit)
			}
		}
		b, status, err := c.get(ctx, u)
		if err != nil {
			pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: part, From: u, To: "", Reason: fmt.Sprintf("page unreadable after retries (status %d): %v", status, err), DetectedAt: now})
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
		for i, it := range p.items {
			f := map[string]*string{}
			flatten("", it, f)
			rec := buildRecord(c.spec, part, "", f, now)
			if rec.EventID == nil {
				// Position plus content: an unchanged item re-read later is a duplicate, a
				// changed one is a new observation (not a conflicting redelivery).
				body, _ := json.Marshal(f)
				rec.EventID = sp(fmt.Sprintf("%s:%s:%d:%s", part, digest([]byte(u))[7:19], i, digest(body)[7:19]))
			}
			pg.Records = append(pg.Records, rec)
		}
		if p.next != "" {
			pg.Next[part] = resolveNext(u, p.next)
			pg.Done = false
		} else {
			pg.Next[part] = "done:" + p.delta
			if p.delta != "" {
				pg.Boundary["delta:"+set] = p.delta
			}
		}
	}
	return pg, nil
}

func (c *httpConnector) Close() error { return nil }
