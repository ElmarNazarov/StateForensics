package security_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

// projectState is everything the store holds for one project: its objects, the jobs that
// belong to it and its ledger events, as canonical JSON lines (audit is compared apart).
func projectState(t *testing.T, st storage.Store, project string) []string {
	t.Helper()
	var buf bytes.Buffer
	if err := st.Backup(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Objects []struct {
			Kind    string          `json:"kind"`
			Project string          `json:"project"`
			ID      string          `json:"id"`
			Doc     json.RawMessage `json:"doc"`
		} `json:"objects"`
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, o := range doc.Objects {
		if o.Project == project || strings.Contains(string(o.Doc), project) {
			out = append(out, o.Kind+"|"+o.Project+"|"+o.ID+"|"+string(o.Doc))
		}
	}
	for _, e := range doc.Events {
		if strings.Contains(string(e), project) {
			out = append(out, "event|"+string(e))
		}
	}
	sort.Strings(out)
	return out
}

func diff(a, b []string) []string {
	seen := map[string]int{}
	for _, x := range a {
		seen[x]++
	}
	for _, x := range b {
		seen[x]--
	}
	var out []string
	for k, n := range seen {
		if n != 0 {
			out = append(out, k[:min(len(k), 200)])
		}
	}
	sort.Strings(out)
	return out
}

var paramRE = regexp.MustCompile(`\{([a-z]+)\}`)

// bundleTokens returns the identifier tokens (idt_...) found in a downloaded bundle.
func bundleTokens(t *testing.T, owner harness.Client, project, bundle string) []string {
	t.Helper()
	code, raw := owner.Raw("GET", "/v1/projects/"+project+"/bundles/"+bundle+"/download", nil)
	if code != 200 {
		t.Fatalf("bundle download: %d", code)
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`idt_[A-Za-z0-9_-]+`)
	set := map[string]bool{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		for _, m := range re.FindAllString(string(b), -1) {
			set[m] = true
		}
	}
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SF-T-33 (cross-project lab attack), SF-T-01, SF-NFR-14: a user of project B walks every
// route of the API that names a project, a job, a token or a bundle, with project A's real
// (leaked) ids in every path parameter and every id swapped for every other (guessed ids of
// the wrong kind), on A's paths and on B's own, with and without a body that carries A's ids.
// Every request on A's paths is refused as not found (or exactly as for a project that does
// not exist), no response anywhere carries an A id
// or A's data, and A's objects, jobs and ledger are byte-for-byte unchanged afterwards. The
// route list comes from the router itself, so a new route is attacked without editing this
// test.
func TestCrossProjectAttackOnEveryRoute(t *testing.T) {
	w := harness.New(t)
	alice, bob, carol := w.Client(t, "alice"), w.Client(t, "bob"), w.Client(t, "carol")
	a := w.RunS1(t, alice, bob, carol, "bob", "carol")
	mallory := w.Client(t, "mallory")
	pb := mallory.Do("POST", "/v1/projects", map[string]any{"name": "attacker"}, 201)["id"].(string)
	if len(a.Trials) == 0 || len(a.Experiments) == 0 || len(a.Bundles) == 0 {
		t.Fatalf("scenario did not produce lab evidence to attack: %+v", a)
	}
	tokens := bundleTokens(t, alice, a.Project, a.Bundles[0])
	if len(tokens) == 0 {
		t.Fatal("bundle has no identifier tokens: the detokenize probe would prove nothing")
	}
	var aliceTokens []map[string]any
	_ = json.Unmarshal(mustRaw(t, alice, "GET", "/v1/tokens"), &struct{ Items *[]map[string]any }{&aliceTokens})
	var tokenIDs []string
	for _, tk := range aliceTokens {
		tokenIDs = append(tokenIDs, tk["id"].(string))
	}
	if len(tokenIDs) == 0 {
		t.Fatal("no token ids of the victim to attack")
	}

	leaked := map[string][]string{
		"source": a.Sources, "finding": {a.Finding}, "plan": {a.Plan}, "bundle": a.Bundles, "rec": {a.Reconciliation},
		"ruleset": {a.RuleSet}, "job": a.Jobs, "gap": a.Gaps, "candidate": a.Candidates, "schedule": {a.Schedule},
		"token": tokenIDs, "subject": {"alice", "bob", "carol"}, "revision": {"1"}, "version": {"0", "1"}, "record": {"1"},
		"action": {"pause", "resume"}, "plugin": {"x"},
	}
	all := append(a.IDs(), tokenIDs...)
	// Data only project A holds: its ids, and the clear business keys of the example.
	needles := append(append([]string{}, all...), "10482", "erp_order_lines.csv", "wms_reservations.jsonl")
	bodies := map[string]any{
		"/reconciliations":       map[string]any{"ruleset_id": a.RuleSet, "cutoff": harness.Cutoff},
		"/lab-rehearse":          map[string]any{},
		"/experiments":           map[string]any{"hypothesis_kind": "downstream_processing_failure"},
		"/experiments/approvals": map[string]any{"hypothesis_kind": "downstream_processing_failure", "decision": "approve", "comment": "x"},
		"/approvals":             map[string]any{"decision": "approve", "scope": "export"},
		"/bundles/detokenize":    map[string]any{"tokens": tokens},
		"/schedules":             map[string]any{"ruleset_id": a.RuleSet, "interval_seconds": 3600, "budget_runs": 1},
		"/members":               map[string]any{"subject": "mallory", "role": "owner"},
		"/snapshot":              map[string]any{"max_pages": 0},
		"/break-glass":           map[string]any{"reason": "x"},
	}

	before := projectState(t, w.Store, a.Project)
	if len(before) < 10 {
		t.Fatalf("project A holds too little state to make the comparison meaningful: %d", len(before))
	}

	var routes [][2]string
	_ = chi.Walk(api.New(w.Svc).Handler().(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route = strings.TrimSuffix(strings.ReplaceAll(route, "/*", ""), "/")
		if strings.HasPrefix(route, "/v1/webhooks") || !strings.Contains(route, "{") {
			return nil // webhooks authenticate by per-source HMAC (own tests); no-id routes hold no A object
		}
		routes = append(routes, [2]string{method, route})
		return nil
	})
	if len(routes) < 80 {
		t.Fatalf("router walk found only %d parameterised routes", len(routes))
	}
	requests := 0
	for _, rt := range routes {
		method, route := rt[0], rt[1]
		params := paramRE.FindAllStringSubmatch(route, -1)
		var assigns []map[string]string
		// Leaked: every parameter gets an A id of its own kind.
		matched := map[string]string{}
		for _, p := range params {
			if v := leaked[p[1]]; len(v) > 0 {
				matched[p[1]] = v[0]
			} else {
				matched[p[1]] = a.Finding
			}
		}
		assigns = append(assigns, matched)
		// Guessed: every A id in every non-project parameter.
		for _, id := range all {
			m := map[string]string{}
			for _, p := range params {
				m[p[1]] = id
			}
			assigns = append(assigns, m)
		}
		var body any
		best := ""
		for suffix, b := range bodies {
			if strings.HasSuffix(route, suffix) && len(suffix) > len(best) {
				body, best = b, suffix
			}
		}
		for _, prj := range []string{a.Project, pb} {
			if prj == pb && method == "DELETE" && route == "/v1/projects/{project}" {
				continue // the attacker deleting its own project would end the B-side probes
			}
			if prj == pb && strings.HasSuffix(route, "/alerts/stream") {
				continue // B's own alert stream is a live SSE feed with no id parameter of A
			}
			for _, as := range assigns {
				path := paramRE.ReplaceAllStringFunc(route, func(s string) string {
					name := s[1 : len(s)-1]
					if name == "project" {
						return prj
					}
					return as[name]
				})
				for _, b := range []any{nil, body} {
					if b == nil && body != nil && method == "GET" {
						continue
					}
					code, raw := mallory.Raw(method, path, b)
					requests++
					label := method + " " + path
					onA := strings.Contains(route, "{project}") && prj == a.Project
					if onA && code != 404 {
						// Not 404 is acceptable only when the answer is the same as for a
						// project that does not exist (e.g. break-glass needs a global admin
						// whatever the project): the victim's project stays indistinguishable.
						ghostCode, ghostRaw := mallory.Raw(method, strings.Replace(path, a.Project, ghost, 1), b)
						if ghostCode != code || problemCode(ghostRaw) != problemCode(raw) || problemDetail(ghostRaw) != problemDetail(raw) {
							t.Errorf("%s on the victim's project: %d %.200s (a missing project answers %d %.200s)", label, code, raw, ghostCode, ghostRaw)
						}
					}
					if !strings.Contains(route, "{project}") && code >= 200 && code < 300 {
						t.Errorf("%s with the victim's id succeeded: %d %.200s", label, code, raw)
					}
					scanned := withoutRandomIDs(raw)
					for _, n := range needles {
						if n != "" && bytes.Contains(scanned, []byte(n)) {
							t.Errorf("%s leaks %q: %.300s", label, n, raw)
							break
						}
					}
				}
			}
		}
	}
	if d := diff(before, projectState(t, w.Store, a.Project)); len(d) > 0 {
		t.Fatalf("%d requests changed project A:\n%s", requests, strings.Join(d, "\n"))
	}
	// The victim's API still works with the token ids the attacker tried to revoke.
	alice.Do("GET", "/v1/projects/"+a.Project+"/findings/"+a.Finding, nil, 200)
	t.Logf("%d routes, %d requests, all refused without a leak", len(routes), requests)
}

// ghost is a well-formed project id that does not exist.
const ghost = "prj_01aaaaaaaaaaaaaaaaaaaaaaaa"

func problemCode(raw []byte) string {
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.Code
}

func problemDetail(raw []byte) string {
	var p struct {
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(raw, &p)
	return p.Detail
}

func mustRaw(t *testing.T, c harness.Client, method, path string) []byte {
	t.Helper()
	code, raw := c.Raw(method, path, nil)
	if code != 200 {
		t.Fatalf("%s %s: %d %s", method, path, code, raw)
	}
	return raw
}

// randomIDs matches the per-request random identifiers of a response (request id and
// correlation reference, hex). They carry no project data, but a short numeric needle such as
// a business key can occur in them by chance: the leak scan ignores their values.
var randomIDs = regexp.MustCompile(`"(request_id|correlation_ref)"\s*:\s*"[^"]*"`)

func withoutRandomIDs(raw []byte) []byte {
	return randomIDs.ReplaceAll(raw, []byte(`"$1":""`))
}

// A numeric needle inside a random request id is no leak; the same value in any other field
// still is.
func TestLeakScanIgnoresRandomRequestIDs(t *testing.T) {
	noise := []byte(`{"code":"NOT_FOUND","request_id":"req_ab41b710482e0eb5","correlation_ref":"10482aa"}`)
	if bytes.Contains(withoutRandomIDs(noise), []byte("10482")) {
		t.Fatalf("random ids still scanned: %s", withoutRandomIDs(noise))
	}
	leak := []byte(`{"detail":"order 10482","request_id":"req_0"}`)
	if !bytes.Contains(withoutRandomIDs(leak), []byte("10482")) {
		t.Fatalf("a value outside the random ids must still be found: %s", withoutRandomIDs(leak))
	}
}
