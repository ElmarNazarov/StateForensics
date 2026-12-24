package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Content-Security-Policy (§17.1, SF-NFR-20). API responses and every non-HTML file get
// strictCSP: nothing may load, run or render from them. HTML pages of the statically
// exported UI carry the framework's inline bootstrap scripts; each page's policy allows
// exactly those scripts by their SHA-256 hash, so 'unsafe-inline' is never a script source.
const strictCSP = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

// pageCSPPrefix and pageCSPSuffix surround the script-src directive of an HTML page.
// style-src has no 'unsafe-inline' either: the exported screens contain no style attribute or
// <style> element, and React applies style props at run time through the CSSOM, which the
// policy does not restrict. Only the framework's built-in error and not-found fallbacks carry
// inline styles; they render unstyled but readable.
const (
	pageCSPPrefix = "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'"
	pageCSPSuffix = "; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	// maxHashedPage bounds the HTML read for hashing; a larger page gets no inline scripts.
	maxHashedPage = 16 << 20
)

type pageCSPEntry struct {
	size int64
	mod  time.Time
	csp  string
}

// pageCSPs caches the policy of each served HTML file, keyed by path and invalidated when the
// file's size or modification time changes (a rebuilt export).
var pageCSPs sync.Map // string -> pageCSPEntry

// serveWebFile serves one file of the exported UI; an HTML file gets its own policy.
func (s *Server) serveWebFile(w http.ResponseWriter, r *http.Request, p string) {
	if strings.EqualFold(filepath.Ext(p), ".html") {
		w.Header().Set("Content-Security-Policy", pageCSP(p))
	}
	http.ServeFile(w, r, p)
}

// pageCSP is the policy of one HTML file. A file that cannot be read gets a policy without
// hashes: its inline scripts are blocked (fail closed).
func pageCSP(p string) string {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() || fi.Size() > maxHashedPage {
		return pageCSPPrefix + pageCSPSuffix
	}
	if v, ok := pageCSPs.Load(p); ok {
		if e := v.(pageCSPEntry); e.size == fi.Size() && e.mod.Equal(fi.ModTime()) {
			return e.csp
		}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return pageCSPPrefix + pageCSPSuffix
	}
	var sb strings.Builder
	sb.WriteString(pageCSPPrefix)
	seen := map[string]bool{}
	for _, body := range inlineScripts(b) {
		h := sha256.Sum256(body)
		src := "'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
		if !seen[src] {
			seen[src] = true
			sb.WriteString(" " + src)
		}
	}
	sb.WriteString(pageCSPSuffix)
	csp := sb.String()
	pageCSPs.Store(p, pageCSPEntry{size: fi.Size(), mod: fi.ModTime(), csp: csp})
	return csp
}

// inlineScripts returns the bodies of the <script> elements without a src attribute, byte for
// byte as the browser hashes them (script content is raw text: no entity decoding).
func inlineScripts(b []byte) [][]byte {
	var out [][]byte
	lower := bytes.ToLower(b)
	for i := 0; ; {
		j := bytes.Index(lower[i:], []byte("<script"))
		if j < 0 {
			return out
		}
		start := i + j + len("<script")
		if start >= len(b) {
			return out
		}
		if c := b[start]; c != '>' && c != '/' && !isHTMLSpace(c) {
			i = start
			continue
		}
		end := tagEnd(b, start)
		if end < 0 {
			return out
		}
		attrs := lower[start:end]
		k := bytes.Index(lower[end+1:], []byte("</script"))
		if k < 0 {
			return out
		}
		body := b[end+1 : end+1+k]
		if !hasAttr(attrs, "src") {
			out = append(out, body)
		}
		i = end + 1 + k + len("</script")
	}
}

// tagEnd returns the index of the '>' closing a start tag, skipping quoted attribute values.
func tagEnd(b []byte, i int) int {
	var quote byte
	for ; i < len(b); i++ {
		c := b[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i
		}
	}
	return -1
}

// hasAttr reports whether a lower-cased attribute list has the named attribute (outside quotes).
func hasAttr(attrs []byte, name string) bool {
	var quote byte
	for i := 0; i < len(attrs); i++ {
		c := attrs[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if (i == 0 || isHTMLSpace(attrs[i-1])) && bytes.HasPrefix(attrs[i:], []byte(name)) {
			n := i + len(name)
			if n == len(attrs) || attrs[n] == '=' || attrs[n] == '/' || isHTMLSpace(attrs[n]) {
				return true
			}
		}
	}
	return false
}

func isHTMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
