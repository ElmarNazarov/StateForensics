package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/stateforensics/stateforensics/internal/service"
)

// Cursor pagination for every list resource (§9, SF-FR-34/35, SF-NFR-16).
//
// A page is {"items": [...], "next": "<cursor>"}; "next" is absent on the last page. Pass it
// back unchanged as ?cursor= to read the following page. Cursors are opaque: they encode the
// last returned key (keyset pagination over the resource's stable id order, so items created
// while a client pages never shift or repeat earlier items) and are bound to the request path
// and its filters, so a cursor replayed against another list or filter is rejected as
// INVALID_INPUT instead of silently returning unrelated rows. ?limit= is optional; values
// above MaxPageLimit are capped, and without it a page holds DefaultPageLimit items.
const (
	DefaultPageLimit = 1000
	MaxPageLimit     = 1000
	cursorPrefix     = "c1_"
)

type cursorDoc struct {
	After string `json:"a"`
	Scope string `json:"s"`
}

type pageReq struct {
	limit int
	after string
	scope string
}

// cursorScope binds a cursor to the list it came from: the path (project, source, ...) and
// every query parameter except the paging ones.
func cursorScope(r *http.Request) string {
	q := url.Values{}
	for k, v := range r.URL.Query() {
		if k == "cursor" || k == "limit" {
			continue
		}
		q[k] = v
	}
	h := sha256.Sum256([]byte(r.URL.Path + "?" + q.Encode()))
	return hex.EncodeToString(h[:8])
}

func encodeCursor(scope, after string) string {
	b, _ := json.Marshal(cursorDoc{After: after, Scope: scope})
	return cursorPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(raw, scope string) (string, error) {
	bad := &service.Error{Code: service.CodeInvalidInput, Status: 400, Message: "invalid cursor: pass back the \"next\" value of the previous page unchanged",
		Fields: map[string]string{"cursor": "invalid"}}
	body, ok := strings.CutPrefix(raw, cursorPrefix)
	if !ok || len(raw) > 2048 {
		return "", bad
	}
	b, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return "", bad
	}
	var d cursorDoc
	if err := json.Unmarshal(b, &d); err != nil || d.After == "" || d.Scope != scope {
		return "", bad
	}
	return d.After, nil
}

// pageParams reads ?limit= and ?cursor=.
func pageParams(r *http.Request) (pageReq, error) {
	q := r.URL.Query()
	p := pageReq{limit: DefaultPageLimit, scope: cursorScope(r)}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return p, &service.Error{Code: service.CodeInvalidInput, Status: 400, Message: "limit must be a positive integer",
				Fields: map[string]string{"limit": "invalid"}}
		}
		p.limit = min(n, MaxPageLimit)
	}
	if c := q.Get("cursor"); c != "" {
		after, err := decodeCursor(c, p.scope)
		if err != nil {
			return p, err
		}
		p.after = after
	}
	return p, nil
}

func (p pageReq) next(last string) string { return encodeCursor(p.scope, last) }

// slicePage returns one page of items ordered by key.
func slicePage[T any](p pageReq, items []T, key func(T) string) page[T] {
	sort.SliceStable(items, func(i, j int) bool { return key(items[i]) < key(items[j]) })
	start := sort.Search(len(items), func(i int) bool { return p.after == "" || key(items[i]) > p.after })
	end := min(start+p.limit, len(items))
	out := page[T]{Items: items[start:end]}
	if out.Items == nil {
		out.Items = []T{}
	}
	if end < len(items) && end > start {
		out.Next = p.next(key(items[end-1]))
	}
	return out
}

// paged serves a list resource: it validates the paging parameters before loading, then
// returns one page ordered by key.
func paged[T any](s *Server, w http.ResponseWriter, r *http.Request, key func(T) string, load func() ([]T, error)) {
	p, err := pageParams(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	items, err := load()
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, slicePage(p, items, key))
}
