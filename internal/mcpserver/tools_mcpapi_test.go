package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stateforensics/stateforensics/internal/client"
	"github.com/stateforensics/stateforensics/internal/mcpserver"
)

// mcpapiStub is a fake REST API: every route in ok answers with JSON, routes in fail answer
// with a problem of the given status and code, and timeline404 makes the first timeline read
// of a finding a 404 (no investigation yet). It records every request it serves.
type mcpapiStub struct {
	mu          sync.Mutex
	ok          map[string]any
	fail        map[string][2]any
	timeline404 bool
	seen        []string
	idem        []string
}

func (s *mcpapiStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	key := r.Method + " " + r.URL.Path
	s.seen = append(s.seen, key)
	if k := r.Header.Get("Idempotency-Key"); k != "" {
		s.idem = append(s.idem, k)
	}
	timelineMissing := s.timeline404 && strings.HasSuffix(r.URL.Path, "/timeline")
	if strings.HasSuffix(r.URL.Path, "/investigate") {
		s.timeline404 = false
	}
	s.mu.Unlock()
	problem := func(status int, code string) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "detail": "stub " + code, "status": status})
	}
	if f, ok := s.fail[key]; ok {
		problem(f[0].(int), f[1].(string))
		return
	}
	if timelineMissing {
		problem(404, "NOT_FOUND")
		return
	}
	v, ok := s.ok[key]
	if !ok {
		problem(404, "NOT_FOUND")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func mcpapiSession(t *testing.T, h http.Handler) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	srvT, cliT := mcp.NewInMemoryTransports()
	go func() { _ = mcpserver.New(client.InProcess(h, "t")).Run(ctx, srvT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, cliT, nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close(); cancel() })
	return cs
}

const mcpapiP = "/v1/projects/p"

// mcpapiRoutes answers every read and lab route a tool uses.
func mcpapiRoutes() map[string]any {
	obj := func(id string) map[string]any { return map[string]any{"id": id} }
	return map[string]any{
		"GET " + mcpapiP + "/sources":                                     map[string]any{"items": []any{obj("src_1")}},
		"GET " + mcpapiP + "/reconciliations/rec_1":                       obj("rec_1"),
		"GET " + mcpapiP + "/reconciliations/rec_1/coverage":              map[string]any{"coverage": 1},
		"POST " + mcpapiP + "/reconciliations":                            map[string]any{"id": "job_1", "state": "QUEUED", "kind": "reconcile"},
		"GET " + mcpapiP + "/findings/f1":                                 obj("f1"),
		"GET " + mcpapiP + "/findings/f1/timeline":                        map[string]any{"events": []any{}},
		"POST " + mcpapiP + "/findings/f1/investigate":                    obj("inv_1"),
		"GET " + mcpapiP + "/findings/f1/hypotheses":                      map[string]any{"hypotheses": []any{}},
		"GET " + mcpapiP + "/findings/f1/experiments":                     map[string]any{"items": []any{}},
		"POST " + mcpapiP + "/findings/f1/recovery-plans":                 obj("plan_1"),
		"POST " + mcpapiP + "/recovery-plans/plan_1/lab-rehearse":         map[string]any{"id": "job_2", "state": "QUEUED", "kind": "rehearse"},
		"GET " + mcpapiP + "/recovery-plans/plan_1":                       obj("plan_1"),
		"GET " + mcpapiP + "/recovery-plans/plan_1/trials":                map[string]any{"items": []any{}},
		"GET " + mcpapiP + "/recovery-plans/plan_1/manifest":              map[string]any{"plan_id": "plan_1"},
		"POST " + mcpapiP + "/recovery-plans/plan_1/export":               obj("bnd_plan"),
		"POST " + mcpapiP + "/findings/f1/export":                         obj("bnd_finding"),
		"POST " + mcpapiP + "/recovery-plans/plan_1/verify-current-state": map[string]any{"status": "UNKNOWN"},
		"POST /v1/jobs/job_1/cancel":                                      map[string]any{"id": "job_1", "state": "CANCELLED"},
	}
}

// §9.3: every tool validates its required arguments, calls exactly the REST routes it
// documents (reads for read-only tools), marks results as untrusted data and turns API
// problems into tool errors carrying the stable error code.
func TestMcpapiToolsCallTheirRoutesAndMapErrors(t *testing.T) {
	P := mcpapiP
	cases := []struct {
		name, tool  string
		args        map[string]any
		fail        []string
		timeline404 bool
		wantErr     string
		wantSeen    []string
	}{
		{"list missing project", "list_sources", map[string]any{"project": ""}, nil, false, "INVALID_INPUT", nil},
		{"list negative limit", "list_sources", map[string]any{"project": "p", "limit": -1}, nil, false, "INVALID_INPUT", nil},
		{"list ok", "list_sources", map[string]any{"project": "p", "limit": 5, "cursor": "c1_x"}, nil, false, "", []string{"GET " + P + "/sources"}},
		{"status missing rec", "get_reconciliation_status", map[string]any{"project": "p", "reconciliation_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"status ok", "get_reconciliation_status", map[string]any{"project": "p", "reconciliation_id": "rec_1"}, nil, false, "",
			[]string{"GET " + P + "/reconciliations/rec_1", "GET " + P + "/reconciliations/rec_1/coverage"}},
		{"status rec fails", "get_reconciliation_status", map[string]any{"project": "p", "reconciliation_id": "rec_1"}, []string{"GET " + P + "/reconciliations/rec_1"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/reconciliations/rec_1"}},
		{"status coverage fails", "get_reconciliation_status", map[string]any{"project": "p", "reconciliation_id": "rec_1"}, []string{"GET " + P + "/reconciliations/rec_1/coverage"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/reconciliations/rec_1", "GET " + P + "/reconciliations/rec_1/coverage"}},
		{"start missing ruleset", "start_reconciliation", map[string]any{"project": "p", "ruleset_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"start ok", "start_reconciliation", map[string]any{"project": "p", "ruleset_id": "rs_1", "idempotency_key": "k-1"}, nil, false, "", []string{"POST " + P + "/reconciliations"}},
		{"start fails", "start_reconciliation", map[string]any{"project": "p", "ruleset_id": "rs_1"}, []string{"POST " + P + "/reconciliations"}, false, "POLICY_DENIED", []string{"POST " + P + "/reconciliations"}},
		{"finding missing id", "get_finding", map[string]any{"project": "p", "finding_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"finding ok", "get_finding", map[string]any{"project": "p", "finding_id": "f1"}, nil, false, "", []string{"GET " + P + "/findings/f1"}},
		{"finding fails", "get_finding", map[string]any{"project": "p", "finding_id": "f1"}, []string{"GET " + P + "/findings/f1"}, false, "POLICY_DENIED", []string{"GET " + P + "/findings/f1"}},
		{"timeline missing id", "get_evidence_timeline", map[string]any{"project": "", "finding_id": "f1"}, nil, false, "INVALID_INPUT", nil},
		{"timeline investigates first", "get_evidence_timeline", map[string]any{"project": "p", "finding_id": "f1"}, nil, true, "",
			[]string{"GET " + P + "/findings/f1/timeline", "POST " + P + "/findings/f1/investigate", "GET " + P + "/findings/f1/timeline", "GET " + P + "/findings/f1/hypotheses", "GET " + P + "/findings/f1/experiments"}},
		{"timeline investigate fails", "get_evidence_timeline", map[string]any{"project": "p", "finding_id": "f1"}, []string{"POST " + P + "/findings/f1/investigate"}, true, "POLICY_DENIED",
			[]string{"GET " + P + "/findings/f1/timeline", "POST " + P + "/findings/f1/investigate"}},
		{"timeline fails", "get_evidence_timeline", map[string]any{"project": "p", "finding_id": "f1"}, []string{"GET " + P + "/findings/f1/timeline"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/findings/f1/timeline"}},
		{"hypotheses fail", "get_evidence_timeline", map[string]any{"project": "p", "finding_id": "f1"}, []string{"GET " + P + "/findings/f1/hypotheses"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/findings/f1/timeline", "GET " + P + "/findings/f1/hypotheses"}},
		{"experiments fail", "get_evidence_timeline", map[string]any{"project": "p", "finding_id": "f1"}, []string{"GET " + P + "/findings/f1/experiments"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/findings/f1/timeline", "GET " + P + "/findings/f1/hypotheses", "GET " + P + "/findings/f1/experiments"}},
		{"propose missing id", "propose_recovery_plan", map[string]any{"project": "p", "finding_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"propose ok", "propose_recovery_plan", map[string]any{"project": "p", "finding_id": "f1"}, nil, false, "", []string{"POST " + P + "/findings/f1/recovery-plans"}},
		{"propose fails", "propose_recovery_plan", map[string]any{"project": "p", "finding_id": "f1"}, []string{"POST " + P + "/findings/f1/recovery-plans"}, false, "POLICY_DENIED",
			[]string{"POST " + P + "/findings/f1/recovery-plans"}},
		{"rehearse missing plan", "rehearse_recovery_plan", map[string]any{"project": "p", "plan_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"rehearse ok", "rehearse_recovery_plan", map[string]any{"project": "p", "plan_id": "plan_1", "idempotency_key": "k-2"}, nil, false, "", []string{"POST " + P + "/recovery-plans/plan_1/lab-rehearse"}},
		{"evidence missing plan", "get_recovery_evidence", map[string]any{"project": "p", "plan_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"evidence plan fails", "get_recovery_evidence", map[string]any{"project": "p", "plan_id": "plan_1"}, []string{"GET " + P + "/recovery-plans/plan_1"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/recovery-plans/plan_1"}},
		{"evidence trials fail", "get_recovery_evidence", map[string]any{"project": "p", "plan_id": "plan_1"}, []string{"GET " + P + "/recovery-plans/plan_1/trials"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/recovery-plans/plan_1", "GET " + P + "/recovery-plans/plan_1/trials"}},
		{"evidence manifest fails", "get_recovery_evidence", map[string]any{"project": "p", "plan_id": "plan_1"}, []string{"GET " + P + "/recovery-plans/plan_1/manifest"}, false, "POLICY_DENIED",
			[]string{"GET " + P + "/recovery-plans/plan_1", "GET " + P + "/recovery-plans/plan_1/trials", "GET " + P + "/recovery-plans/plan_1/manifest"}},
		{"export needs a target", "export_forensic_case", map[string]any{"project": "p"}, nil, false, "INVALID_INPUT", nil},
		{"export finding", "export_forensic_case", map[string]any{"project": "p", "finding_id": "f1"}, nil, false, "", []string{"POST " + P + "/findings/f1/export"}},
		{"export plan", "export_forensic_case", map[string]any{"project": "p", "plan_id": "plan_1", "finding_id": "f1"}, nil, false, "", []string{"POST " + P + "/recovery-plans/plan_1/export"}},
		{"export fails", "export_forensic_case", map[string]any{"project": "p", "plan_id": "plan_1"}, []string{"POST " + P + "/recovery-plans/plan_1/export"}, false, "APPROVAL_REQUIRED",
			[]string{"POST " + P + "/recovery-plans/plan_1/export"}},
		{"verify missing plan", "verify_current_state", map[string]any{"project": "", "plan_id": "plan_1"}, nil, false, "INVALID_INPUT", nil},
		{"verify ok", "verify_current_state", map[string]any{"project": "p", "plan_id": "plan_1"}, nil, false, "", []string{"POST " + P + "/recovery-plans/plan_1/verify-current-state"}},
		{"verify fails", "verify_current_state", map[string]any{"project": "p", "plan_id": "plan_1"}, []string{"POST " + P + "/recovery-plans/plan_1/verify-current-state"}, false, "POLICY_DENIED",
			[]string{"POST " + P + "/recovery-plans/plan_1/verify-current-state"}},
		{"cancel missing job", "cancel_job", map[string]any{"job_id": ""}, nil, false, "INVALID_INPUT", nil},
		{"cancel ok", "cancel_job", map[string]any{"job_id": "job_1"}, nil, false, "", []string{"POST /v1/jobs/job_1/cancel"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stub := &mcpapiStub{ok: mcpapiRoutes(), fail: map[string][2]any{}, timeline404: c.timeline404}
			for _, f := range c.fail {
				code := "POLICY_DENIED"
				if strings.HasSuffix(f, "/export") {
					code = "APPROVAL_REQUIRED"
				}
				stub.fail[f] = [2]any{403, code}
			}
			isErr, out, text := call(t, mcpapiSession(t, stub), c.tool, c.args)
			if c.wantErr != "" {
				if !isErr || out["error"] != c.wantErr {
					t.Fatalf("want tool error %s, got %v %s", c.wantErr, isErr, text)
				}
			} else if isErr || !strings.HasPrefix(text, mcpserver.UntrustedNote) {
				t.Fatalf("want an untrusted-marked result, got %v %s", isErr, text)
			}
			if !slices.Equal(stub.seen, c.wantSeen) {
				t.Fatalf("requests %v, want %v", stub.seen, c.wantSeen)
			}
		})
	}
}

// Job-creating tools forward the agent's idempotency key; exports name the download path.
func TestMcpapiIdempotencyKeysAndExportDownloadPath(t *testing.T) {
	stub := &mcpapiStub{ok: mcpapiRoutes(), fail: map[string][2]any{}}
	cs := mcpapiSession(t, stub)
	if isErr, _, text := call(t, cs, "start_reconciliation", map[string]any{"project": "p", "ruleset_id": "rs_1", "idempotency_key": "agent-key-1"}); isErr {
		t.Fatal(text)
	}
	if isErr, _, text := call(t, cs, "rehearse_recovery_plan", map[string]any{"project": "p", "plan_id": "plan_1", "idempotency_key": "agent-key-2"}); isErr {
		t.Fatal(text)
	}
	if !slices.Equal(stub.idem, []string{"agent-key-1", "agent-key-2"}) {
		t.Fatalf("idempotency keys %v", stub.idem)
	}
	_, _, text := call(t, cs, "export_forensic_case", map[string]any{"project": "p", "finding_id": "f1"})
	var b map[string]any
	if err := json.Unmarshal([]byte(text[strings.Index(text, "{"):]), &b); err != nil {
		t.Fatal(err)
	}
	if b["id"] != "bnd_finding" || b["download"] != "/v1/projects/p/bundles/bnd_finding/download" {
		t.Fatalf("export result %v", b)
	}
}

// Summary resources cap embedded lists (total + truncated) and map API problems: not found
// is a resource-not-found error, any other problem carries its stable code.
func TestMcpapiSummaryResourcesCapListsAndMapErrors(t *testing.T) {
	ctx := context.Background()
	var many []any
	for i := range 25 {
		many = append(many, map[string]any{"id": fmt.Sprintf("src_%02d", i)})
	}
	routes := func() map[string]any {
		return map[string]any{
			"GET " + mcpapiP:                      map[string]any{"id": "p", "name": "demo"},
			"GET " + mcpapiP + "/sources":         map[string]any{"items": many},
			"GET " + mcpapiP + "/reconciliations": map[string]any{"items": []any{}},
			"GET " + mcpapiP + "/findings/f1":     map[string]any{"id": "f1", "category": "CONFIRMED_MISMATCH"},
		}
	}
	stub := &mcpapiStub{ok: routes(), fail: map[string][2]any{}}
	cs := mcpapiSession(t, stub)
	r, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "stateforensics://projects/p/summary"})
	if err != nil {
		t.Fatal(err)
	}
	data := readJSON(t, r)["data"].(map[string]any)
	srcs := data["sources"].(map[string]any)
	recs := data["reconciliations"].(map[string]any)
	if len(srcs["items"].([]any)) != 20 || srcs["total"] != float64(25) || srcs["truncated"] != true {
		t.Fatalf("sources not capped: total=%v truncated=%v", srcs["total"], srcs["truncated"])
	}
	if items, ok := recs["items"].([]any); !ok || len(items) != 0 || recs["truncated"] != false {
		t.Fatalf("empty reconciliations: %v", recs)
	}
	r, err = cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "stateforensics://projects/p/findings/f1"})
	if err != nil {
		t.Fatal(err)
	}
	if f := readJSON(t, r)["data"].(map[string]any)["finding"].(map[string]any); f["id"] != "f1" {
		t.Fatalf("case summary %v", f)
	}
	for _, c := range []struct {
		uri, fail, want string
	}{
		{"stateforensics://projects/p/summary", "GET " + mcpapiP, "not found"},
		{"stateforensics://projects/p/summary", "GET " + mcpapiP + "/sources", "POLICY_DENIED"},
		{"stateforensics://projects/p/summary", "GET " + mcpapiP + "/reconciliations", "POLICY_DENIED"},
		{"stateforensics://projects/p/findings/f1", "GET " + mcpapiP + "/findings/f1", "POLICY_DENIED"},
		{"stateforensics://projects/p/findings/f2", "", "not found"},
	} {
		st := &mcpapiStub{ok: routes(), fail: map[string][2]any{}}
		if c.fail != "" {
			st.fail[c.fail] = [2]any{403, "POLICY_DENIED"}
			if c.want == "not found" {
				st.fail[c.fail] = [2]any{404, "NOT_FOUND"}
			}
		}
		_, err := mcpapiSession(t, st).ReadResource(ctx, &mcp.ReadResourceParams{URI: c.uri})
		if err == nil || !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(c.want)) {
			t.Errorf("%s with %q failing: %v, want %q", c.uri, c.fail, err, c.want)
		}
	}
}

// resources/list skips project ids that are not opaque API ids and maps list failures: an
// invalid cursor is an invalid-params error, other problems carry their stable code.
func TestMcpapiResourceListFiltersIDsAndMapsErrors(t *testing.T) {
	ctx := context.Background()
	stub := &mcpapiStub{ok: map[string]any{"GET /v1/projects": map[string]any{"items": []any{
		map[string]any{"id": "prj_ok", "name": "fine"}, map[string]any{"id": "../escape", "name": "bad"}, map[string]any{"id": "", "name": "empty"},
	}, "next": "c1_next"}}, fail: map[string][2]any{}}
	res, err := mcpapiSession(t, stub).ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Resources) != 1 || res.Resources[0].URI != "stateforensics://projects/prj_ok/summary" || res.Resources[0].Title != "fine" || res.NextCursor != "c1_next" {
		t.Fatalf("resources %+v next %q", res.Resources, res.NextCursor)
	}
	for status, want := range map[int]string{400: "invalid cursor", 403: "POLICY_DENIED"} {
		code := "POLICY_DENIED"
		if status == 400 {
			code = "INVALID_INPUT"
		}
		st := &mcpapiStub{ok: map[string]any{}, fail: map[string][2]any{"GET /v1/projects": {status, code}}}
		if _, err := mcpapiSession(t, st).ListResources(ctx, &mcp.ListResourcesParams{Cursor: "c1_x"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("list failing with %d: %v, want %q", status, err, want)
		}
	}
}

// The Streamable HTTP endpoint refuses a token the API does not resolve to a subject and
// does not mistake an API outage for an invalid token; behind TLS its metadata names an
// https resource.
func TestMcpapiHTTPTokenVerificationEdges(t *testing.T) {
	whoami := map[string]http.HandlerFunc{
		"no-subject": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"subject":""}`)) },
		"api-down": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"code":"INTERNAL_ERROR","detail":"down"}`))
		},
	}
	for name, h := range whoami {
		srv := httptest.NewServer(mcpserver.HTTPHandler(func(string) *client.Client { return client.InProcess(h, "t") }, mcpserver.HTTPOptions{}))
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer sf_synthetic")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		srv.Close()
		want := http.StatusUnauthorized
		if name == "api-down" {
			want = http.StatusInternalServerError
		}
		if resp.StatusCode != want {
			t.Errorf("%s: status %d, want %d", name, resp.StatusCode, want)
		}
		if name == "no-subject" && !strings.Contains(resp.Header.Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource/mcp") {
			t.Errorf("challenge %q lacks the metadata URL", resp.Header.Get("WWW-Authenticate"))
		}
	}
	srv := httptest.NewTLSServer(mcpserver.HTTPHandler(func(string) *client.Client { return nil }, mcpserver.HTTPOptions{}))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + mcpserver.ProtectedResourceMetadataPath + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var md map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&md)
	if md["resource"] != srv.URL {
		t.Fatalf("resource over TLS = %v, want %s", md["resource"], srv.URL)
	}
	if got := mcpserver.MetadataURL("::not a url"); got != "" {
		t.Fatalf("MetadataURL of an invalid resource = %q", got)
	}
}
