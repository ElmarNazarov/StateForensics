package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Identifier tokenization for sanitized bundles (spec §8.6, §8.1 "IDs synthetic/tokenized in
// artifacts"). Identifiers (logical entity ids, entity-key and id-typed field values, event
// ids and correlation references) are replaced by deterministic tokens:
//
//	idt_<base32(nonce || AES-256-GCM(key, nonce, value))>,  nonce = HMAC-SHA256(mac key, value)[:12]
//
// Both keys are derived from the project's secret salt, so a value always maps to the same
// token within a project (joins, parents and correlation survive, and bundles of one project
// can be compared) and a token can be turned back into the value only with the project key
// (DetokenizeIdentifiers). The construction is deterministic by design: it reveals equality
// of identifiers, nothing else.

const (
	idTokenPrefix = "idt_"
	idTokenAAD    = "stateforensics bundle identifier v1"
)

var idB32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// maskedTokens matches identifier and restricted-field tokens; leak checks skip them, so a
// clear value that happens to occur inside a token's random text is not a leak.
var maskedTokens = regexp.MustCompile(`idt_[a-z2-7]+|tok:[0-9a-f]+`)

// idRefKeys are envelope fields that carry identifiers of the source system.
var idRefKeys = []string{"event_id", "transaction_ref", "causation_ref", "correlation_ref", "trace_ref", "span_ref", "parent_span_ref", "before_ref", "after_ref"}

func hmacSum(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}

func idKeys(salt string) (cipher.AEAD, []byte, error) {
	if salt == "" {
		return nil, nil, errors.New("the project has no tokenization key")
	}
	blk, err := aes.NewCipher(hmacSum([]byte(salt), "stateforensics/bundle-identifiers/enc/v1"))
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, nil, err
	}
	return gcm, hmacSum([]byte(salt), "stateforensics/bundle-identifiers/siv/v1"), nil
}

// idTokenizer replaces identifiers with project-keyed tokens and remembers the clear values
// for the leak check.
type idTokenizer struct {
	aead   cipher.AEAD
	mac    []byte
	fields map[string]map[string]bool // source -> identifier field names (source and logical)
	clear  map[string]bool
	pairs  map[string]string // clear identifier (value or whole logical id) -> its token form
}

func newIDTokenizer(salt string, fields map[string]map[string]bool) (*idTokenizer, error) {
	aead, mac, err := idKeys(salt)
	if err != nil {
		return nil, err
	}
	return &idTokenizer{aead: aead, mac: mac, fields: fields, clear: map[string]bool{}, pairs: map[string]string{}}, nil
}

func (t *idTokenizer) token(clear string) string {
	if clear == "" {
		return clear
	}
	t.clear[clear] = true
	nonce := hmacSum(t.mac, clear)[:12]
	ct := t.aead.Seal(nil, nonce, []byte(clear), []byte(idTokenAAD))
	tok := idTokenPrefix + strings.ToLower(idB32.EncodeToString(append(nonce, ct...)))
	t.pairs[clear] = tok
	return tok
}

// logicalID tokenizes the key part of "<entity type>:<key>"; the entity type is a rule
// identifier, not data, and stays readable.
func (t *idTokenizer) logicalID(lid string) string {
	et, rest, ok := strings.Cut(lid, ":")
	if !ok || et == "" || rest == "" {
		return t.token(lid)
	}
	t.clear[lid] = true
	tok := et + ":" + t.token(rest)
	t.pairs[lid] = tok
	return tok
}

// text replaces the identifiers already tokenized in structured evidence wherever they
// occur in free-form or descriptive files (plan, trials, verifications): whole logical ids
// and values of four or more characters, longest first, numbers only as whole tokens.
// Shorter values are left alone; the leak check decides whether the result may leave.
func (t *idTokenizer) text(s string) string {
	clears := make([]string, 0, len(t.pairs))
	for c := range t.pairs {
		if utf8.RuneCountInString(c) >= 4 {
			clears = append(clears, c)
		}
	}
	sort.Slice(clears, func(i, j int) bool {
		if len(clears[i]) != len(clears[j]) {
			return len(clears[i]) > len(clears[j])
		}
		return clears[i] < clears[j]
	})
	for _, c := range clears {
		tok := t.pairs[c]
		if isNumeric(c) {
			re := regexp.MustCompile(`(^|[^\pL\pN])` + regexp.QuoteMeta(c) + `($|[^\pL\pN])`)
			s = re.ReplaceAllString(s, "${1}"+strings.ReplaceAll(tok, "$", "$")+"${2}")
			continue
		}
		s = strings.ReplaceAll(s, c, tok)
		if esc, _ := json.Marshal(c); string(esc[1:len(esc)-1]) != c {
			s = strings.ReplaceAll(s, string(esc[1:len(esc)-1]), tok)
		}
	}
	return s
}

func isNumeric(v string) bool {
	return v != "" && strings.IndexFunc(v, func(r rune) bool { return !unicode.IsDigit(r) && r != '.' && r != '-' }) < 0
}

// detokenizeID reverses a token with the project's salt; false for a token of another
// project, a corrupted token or anything that is not a token.
func detokenizeID(salt, tok string) (string, bool) {
	body, ok := strings.CutPrefix(tok, idTokenPrefix)
	if !ok {
		return "", false
	}
	aead, mac, err := idKeys(salt)
	if err != nil {
		return "", false
	}
	raw, err := idB32.DecodeString(strings.ToUpper(body))
	if err != nil || len(raw) < 12+aead.Overhead() {
		return "", false
	}
	pt, err := aead.Open(nil, raw[:12], raw[12:], []byte(idTokenAAD))
	if err != nil || !hmac.Equal(hmacSum(mac, string(pt))[:12], raw[:12]) {
		return "", false
	}
	return string(pt), true
}

func (t *idTokenizer) str(m map[string]json.RawMessage, key string, f func(string) string) {
	var s string
	if raw, ok := m[key]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
		m[key], _ = json.Marshal(f(s))
	}
}

// fieldValues tokenizes the identifier fields of one source's field map (typed values
// {"t": type, "v": value}); the token is a string.
func (t *idTokenizer) fieldValues(source string, fields map[string]json.RawMessage) {
	for name, raw := range fields {
		if !t.fields[source][name] {
			continue
		}
		var v struct {
			T string          `json:"t"`
			V json.RawMessage `json:"v"`
		}
		if json.Unmarshal(raw, &v) != nil || len(v.V) == 0 || v.T == "absent" || v.T == "null" || string(v.V) == "null" {
			continue
		}
		clear := string(v.V)
		var s string
		if json.Unmarshal(v.V, &s) == nil {
			clear = s
		}
		fields[name], _ = json.Marshal(map[string]string{"t": "str", "v": t.token(clear)})
	}
}

func (t *idTokenizer) events(evs []json.RawMessage) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(evs))
	for _, e := range evs {
		var m map[string]json.RawMessage
		if json.Unmarshal(e, &m) != nil {
			continue
		}
		for _, k := range idRefKeys {
			t.str(m, k, t.token)
		}
		t.str(m, "logical_entity_id", t.logicalID)
		var src string
		_ = json.Unmarshal(m["source"], &src)
		var fields map[string]json.RawMessage
		if json.Unmarshal(m["fields"], &fields) == nil && fields != nil {
			t.fieldValues(src, fields)
			m["fields"], _ = json.Marshal(fields)
		}
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out
}

func (t *idTokenizer) views(vs []json.RawMessage) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(vs))
	for _, v := range vs {
		var m map[string]json.RawMessage
		if json.Unmarshal(v, &m) != nil {
			continue
		}
		t.str(m, "logical_id", t.logicalID)
		t.str(m, "parent", t.logicalID)
		var srcs map[string]map[string]json.RawMessage
		if json.Unmarshal(m["sources"], &srcs) == nil {
			for name, st := range srcs {
				var fields map[string]json.RawMessage
				if json.Unmarshal(st["fields"], &fields) == nil && fields != nil {
					t.fieldValues(name, fields)
					st["fields"], _ = json.Marshal(fields)
				}
				var hist []map[string]json.RawMessage
				if json.Unmarshal(st["history"], &hist) == nil && hist != nil {
					for _, h := range hist {
						t.fieldValues(name, h)
					}
					st["history"], _ = json.Marshal(hist)
				}
				var ev []map[string]json.RawMessage
				if json.Unmarshal(st["evidence"], &ev) == nil && ev != nil {
					for _, r := range ev {
						t.str(r, "event_id", t.token)
					}
					st["evidence"], _ = json.Marshal(ev)
				}
			}
			m["sources"], _ = json.Marshal(srcs)
		}
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out
}

func (t *idTokenizer) parents(p map[string]string) map[string]string {
	out := make(map[string]string, len(p))
	for child, parent := range p {
		out[t.logicalID(child)] = t.logicalID(parent)
	}
	return out
}

// identity tokenizes the event and logical ids of the pipeline's identity provenance links;
// method and crosswalk validity carry no identifiers.
func (t *idTokenizer) identity(links []json.RawMessage) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(links))
	for _, l := range links {
		var m map[string]json.RawMessage
		if json.Unmarshal(l, &m) != nil {
			continue
		}
		t.str(m, "event_id", t.token)
		t.str(m, "logical_id", t.logicalID)
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out
}

// caseInputs tokenizes the logical ids in unknown_at_cutoff (keys and parents); unresolved
// and orphaned are keyed by entity type and name sources only.
func (t *idTokenizer) caseInputs(in map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = v
	}
	var u map[string]map[string]json.RawMessage
	if raw, ok := in["unknown_at_cutoff"]; ok && json.Unmarshal(raw, &u) == nil && u != nil {
		tu := make(map[string]map[string]json.RawMessage, len(u))
		for lid, entry := range u {
			t.str(entry, "parent", t.logicalID)
			tu[t.logicalID(lid)] = entry
		}
		out["unknown_at_cutoff"], _ = json.Marshal(tu)
	}
	return out
}

// sibling is the part of another finding of the same run that the impact scope needs (rule,
// version, category and logical id), with the logical id tokenized and everything else that
// could carry values dropped.
func (t *idTokenizer) sibling(raw json.RawMessage) (json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil, false
	}
	var lid, rule string
	_ = json.Unmarshal(m["logical_id"], &lid)
	_ = json.Unmarshal(m["rule_id"], &rule)
	tl := t.logicalID(lid)
	h := sha256.Sum256([]byte(tl + "\x1f" + rule))
	m["logical_id"], _ = json.Marshal(tl)
	m["finding_id"], _ = json.Marshal("f-" + hex.EncodeToString(h[:])[:20] + "-r1")
	for _, k := range []string{"expected", "actual", "supersedes", "comparable_cutoff"} {
		m[k] = json.RawMessage("null")
	}
	m["reason"] = json.RawMessage(`""`)
	for _, k := range []string{"unknowns", "evidence", "occurrences"} {
		m[k] = json.RawMessage("[]")
	}
	b, _ := json.Marshal(m)
	return b, true
}

// leak names the first file that still contains a clear identifier. Values of four or more
// characters are searched for (numbers as a token bounded by non-alphanumeric characters,
// other values as any substring, also in their JSON-escaped form) after removing tokens,
// ledger positions, digests and timestamps (structuralFree of the restricted-field
// tokenizer). Shorter values (line numbers such as "1") cannot be told apart from ordinary
// numbers and are not searched for; they are still tokenized wherever they are identifiers.
func (t *idTokenizer) leak(files []map[string]string, structural *tokenizer) string {
	type needle struct {
		s     string
		token bool
	}
	var needles []needle
	for v := range t.clear {
		if utf8.RuneCountInString(v) < 4 {
			continue
		}
		numeric := isNumeric(v)
		esc, _ := json.Marshal(v)
		for _, form := range []string{v, string(esc[1 : len(esc)-1])} {
			needles = append(needles, needle{s: form, token: numeric})
		}
	}
	if len(needles) == 0 {
		return ""
	}
	for _, f := range files {
		content := structural.structuralFree(maskedTokens.ReplaceAllString(f["content"], " "))
		for _, n := range needles {
			if (n.token && containsToken(content, n.s)) || (!n.token && strings.Contains(content, n.s)) {
				return f["path"]
			}
		}
	}
	return ""
}

// identifierFields maps each source of the case to the fields that carry identifiers: the
// source's key fields and fields declared with type "id", the logical entity keys of the
// entity types the source is bound to, and the logical names the rule set maps onto them.
func (s *Service) identifierFields(ctx context.Context, project string, c *caseContext) (map[string]map[string]bool, error) {
	var ets map[string]struct {
		Key     []string `json:"key"`
		Sources map[string]struct {
			Key      []string          `json:"key"`
			FieldMap map[string]string `json:"fieldMap"`
		} `json:"sources"`
	}
	_ = json.Unmarshal(c.Doc.EntityTypes, &ets)
	out := map[string]map[string]bool{}
	for _, name := range c.Rec.Sources {
		src, err := s.sourceByName(ctx, project, name)
		if errors.Is(err, storage.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		set := map[string]bool{}
		for _, ks := range src.Spec.Keys {
			for _, k := range ks {
				set[k] = true
			}
		}
		for f, d := range src.Spec.Fields {
			if d.Type == "id" {
				set[f] = true
			}
		}
		for _, et := range ets {
			b, ok := et.Sources[src.Spec.SourceID]
			if !ok {
				continue
			}
			for _, k := range append(append([]string{}, et.Key...), b.Key...) {
				set[k] = true
			}
			for logical, sf := range b.FieldMap {
				if set[sf] {
					set[logical] = true
				}
			}
		}
		out[src.Spec.SourceID] = set
	}
	return out, nil
}

// DetokenizeRequest lists identifier tokens (idt_...) from a bundle of this project.
type DetokenizeRequest struct {
	Tokens []string `json:"tokens"`
}

// DetokenizeResult maps each token of this project to its clear identifier; tokens that are
// not identifier tokens of this project (another project's, corrupted, restricted-field
// tok:... digests, which are one-way) are listed as unresolved.
type DetokenizeResult struct {
	Identifiers map[string]string `json:"identifiers"`
	Unresolved  []string          `json:"unresolved"`
}

// DetokenizeIdentifiers reverses identifier tokens with the project key. It needs export
// permission (the same people who may produce the bundle) and is audited.
func (s *Service) DetokenizeIdentifiers(ctx context.Context, project string, req DetokenizeRequest) (DetokenizeResult, error) {
	if _, err := s.authorize(ctx, project, auth.BundleExport); err != nil {
		return DetokenizeResult{}, err
	}
	if len(req.Tokens) == 0 || len(req.Tokens) > 1000 {
		return DetokenizeResult{}, Invalid("tokens: between 1 and 1000 identifier tokens required")
	}
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		return DetokenizeResult{}, err
	}
	res := DetokenizeResult{Identifiers: map[string]string{}, Unresolved: []string{}}
	for _, tok := range req.Tokens {
		if v, ok := detokenizeID(salt, tok); ok {
			res.Identifiers[tok] = v
		} else {
			res.Unresolved = append(res.Unresolved, tok)
		}
	}
	s.audit(ctx, project, "bundle.detokenize", project, map[string]any{"tokens": len(req.Tokens), "resolved": len(res.Identifiers)})
	return res, nil
}
