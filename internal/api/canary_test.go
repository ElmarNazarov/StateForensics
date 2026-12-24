package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// syncBuffer is a log sink shared by concurrent handlers.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// canaryAI records every request handed to the AI provider (the prompt material).
type canaryAI struct {
	mu  sync.Mutex
	got []service.AIRequest
}

func (a *canaryAI) Name() string                  { return "canary-recorder" }
func (a *canaryAI) Supports(provider string) bool { return provider == "local" }
func (a *canaryAI) Propose(_ context.Context, req service.AIRequest) ([]json.RawMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.got = append(a.got, req)
	return nil, nil
}

// recorder is an API client that keeps every response body it receives.
type recorder struct {
	t     *testing.T
	base  string
	token string
	seen  *[]string
}

func (c recorder) raw(method, path string, in any) (int, []byte) {
	c.t.Helper()
	var rd io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, rd)
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var hdr strings.Builder
	_ = resp.Header.Write(&hdr)
	*c.seen = append(*c.seen, method+" "+path+"\n"+hdr.String()+"\n"+string(b))
	return resp.StatusCode, b
}

func (c recorder) do(method, path string, in any, want int) map[string]any {
	c.t.Helper()
	code, b := c.raw(method, path, in)
	if code != want {
		c.t.Fatalf("%s %s: %d (want %d) %s", method, path, code, want, b)
	}
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

// SF-NFR-14: a synthetic canary credential seeded into a source is used to read it, and then
// never appears in API responses (including errors and headers), logs, metrics, AI requests,
// exported bundles or anything the platform persists. The whole S1 flow runs over the REST
// API: onboarding, ingest, reconciliation, AI-assisted investigation, lab rehearsal, export.
func TestCanarySecretNeverLeaves(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	canary := "sfcanary-" + hex.EncodeToString(nonce)
	needles := []string{canary, base64.StdEncoding.EncodeToString([]byte(canary)), base64.RawURLEncoding.EncodeToString([]byte(canary)), url.QueryEscape("Bearer " + canary)}

	// Every log line of the API and the service goes to logs, at debug level.
	logs := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	// The ERP is a REST endpoint that serves its order lines only to the canary bearer token.
	var authed, refused atomic.Int64
	erpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+canary {
			refused.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		authed.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[
{"order_no":"10482","line":"1","qty":"10","status":"APPROVED","updated_at":"2026-12-19T10:00:00Z"},
{"order_no":"10483","line":"1","qty":"5","status":"APPROVED","updated_at":"2026-12-19T10:00:00Z"},
{"order_no":"10484","line":"1","qty":"7","status":"DRAFT","updated_at":"2026-12-19T10:00:00Z"}]}`)
	}))
	t.Cleanup(erpSrv.Close)
	erpURL, _ := url.Parse(erpSrv.URL)

	dir := t.TempDir()
	wms, err := os.ReadFile("../service/testdata/s1/wms_reservations.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wms_reservations.jsonl"), wms, 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir, AllowHosts: []string{erpURL.Host}})
	svc.Jobs.Inline = true
	runner, stop, err := lab.StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	svc.Lab = runner
	ai := &canaryAI{}
	svc.AI = ai
	srv := httptest.NewServer(api.New(svc).Handler())
	t.Cleanup(srv.Close)
	mint := func(subject string, scopes []string) string {
		tok, _, err := auth.IssueToken(context.Background(), st, subject, scopes, nil, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	var seen []string
	alice := recorder{t: t, base: srv.URL, token: mint("alice", nil), seen: &seen}
	bob := recorder{t: t, base: srv.URL, token: mint("bob", nil), seen: &seen}
	carol := recorder{t: t, base: srv.URL, token: mint("carol", nil), seen: &seen}
	root := recorder{t: t, base: srv.URL, token: mint("root", []string{"admin"}), seen: &seen}
	anon := recorder{t: t, base: srv.URL, seen: &seen}

	pid := alice.do("POST", "/v1/projects", map[string]any{"name": "canary"}, 201)["id"].(string)
	alice.do("POST", "/v1/projects/"+pid+"/members", map[string]any{"subject": "bob", "role": domain.RoleReviewer}, 201)
	// Sources need four-eyes approval: a second member with source.approve.
	alice.do("POST", "/v1/projects/"+pid+"/members", map[string]any{"subject": "carol", "role": domain.RoleAdmin}, 201)
	secretEnv := sources.ProjectSecretEnvPrefix(pid) + "ERP_TOKEN"
	t.Setenv(secretEnv, canary)

	erpSpec := domain.SourceSpec{SourceID: "erp", Adapter: "rest-v1", Location: erpSrv.URL + "/orders", SecretRef: "env://" + secretEnv, SchemaVersion: "erp-v1",
		Scope: domain.SourceScope{EntityType: "order_line"}, Keys: map[string][]string{"order_line": {"order_no", "line"}},
		Fields: map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}},
		Time:   domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "updated_at"}, Completeness: "declared-complete"}
	wmsSpec := domain.SourceSpec{SourceID: "warehouse", Adapter: "jsonl-v1", Location: "wms_reservations.jsonl", SchemaVersion: "wms-v1",
		Scope: domain.SourceScope{EntityType: "reservation"}, Keys: map[string][]string{"reservation": {"external_order_id", "line_no"}},
		Fields:  map[string]domain.FieldDef{"external_order_id": {Type: "id"}, "line_no": {Type: "id"}, "reserved_qty": {Type: "integer"}},
		EventID: domain.EventIDSpec{Field: "event_id"}, Time: domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "ts"}, Completeness: "declared-complete"}
	var sids []string
	for _, spec := range []domain.SourceSpec{erpSpec, wmsSpec} {
		sid := alice.do("POST", "/v1/projects/"+pid+"/sources", spec, 201)["id"].(string)
		sids = append(sids, sid)
		alice.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/validate", nil, 200)
		carol.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/approve", nil, 200)
		job := alice.do("POST", "/v1/projects/"+pid+"/sources/"+sid+"/snapshot", map[string]any{"max_pages": 0}, 202)
		if job["state"] != string(domain.JobSucceeded) {
			t.Fatalf("ingest %s: %v", spec.SourceID, job)
		}
	}
	if authed.Load() == 0 {
		t.Fatal("the ERP was never read with the canary credential: the test would prove nothing")
	}

	rules, err := os.ReadFile("../service/testdata/s1/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	_ = json.Unmarshal(rules, &doc)
	rs := alice.do("POST", "/v1/projects/"+pid+"/rulesets", doc, 201)["id"].(string)
	bob.do("POST", "/v1/projects/"+pid+"/rulesets/"+rs+"/approve", nil, 200)
	rec := alice.do("POST", "/v1/projects/"+pid+"/reconciliations", map[string]any{"ruleset_id": rs, "cutoff": "2026-12-19T10:30:00Z"}, 202)
	if rec["state"] != string(domain.JobSucceeded) {
		t.Fatalf("reconciliation: %v", rec)
	}
	found := alice.do("GET", "/v1/projects/"+pid+"/findings?category=CONFIRMED_MISMATCH", nil, 200)["items"].([]any)
	if len(found) != 1 {
		t.Fatalf("findings: %v", found)
	}
	fid := found[0].(map[string]any)["id"].(string)
	alice.do("GET", "/v1/projects/"+pid+"/findings/"+fid, nil, 200)
	alice.do("PUT", "/v1/projects/"+pid+"/ai", map[string]any{"enabled": true, "provider": "local"}, 200)
	alice.do("POST", "/v1/projects/"+pid+"/findings/"+fid+"/investigate", map[string]any{"use_ai": true}, 201)
	if len(ai.got) == 0 {
		t.Fatal("the AI provider was never called: the prompt check would prove nothing")
	}
	for _, part := range []string{"/timeline", "/graph", "/hypotheses"} {
		alice.do("GET", "/v1/projects/"+pid+"/findings/"+fid+part, nil, 200)
	}
	plan := alice.do("POST", "/v1/projects/"+pid+"/findings/"+fid+"/recovery-plans", nil, 201)["id"].(string)
	bob.do("POST", "/v1/projects/"+pid+"/recovery-plans/"+plan+"/approvals", map[string]any{"decision": "approve", "scope": "lab_rehearsal"}, 201)
	if rj := alice.do("POST", "/v1/projects/"+pid+"/recovery-plans/"+plan+"/lab-rehearse", map[string]any{}, 202); rj["state"] != string(domain.JobSucceeded) {
		t.Fatalf("rehearsal: %v", rj)
	}
	alice.do("GET", "/v1/projects/"+pid+"/recovery-plans/"+plan+"/trials", nil, 200)
	bob.do("POST", "/v1/projects/"+pid+"/recovery-plans/"+plan+"/approvals", map[string]any{"decision": "approve", "scope": "export"}, 201)
	bid := alice.do("POST", "/v1/projects/"+pid+"/recovery-plans/"+plan+"/export", nil, 201)["id"].(string)
	alice.do("GET", "/v1/projects/"+pid+"/bundles/"+bid, nil, 200)
	code, bundle := alice.raw("GET", "/v1/projects/"+pid+"/bundles/"+bid+"/download", nil)
	if code != 200 || len(bundle) == 0 {
		t.Fatalf("bundle download: %d", code)
	}

	// Every read surface a user, an operator or a scraper can reach.
	for _, p := range []string{"", "/sources", "/jobs", "/audit", "/policy", "/gaps", "/reconciliations", "/recovery-plans", "/rulesets/" + rs} {
		alice.do("GET", "/v1/projects/"+pid+p, nil, 200)
	}
	for _, sid := range sids {
		for _, p := range []string{"", "/checkpoints", "/gaps", "/quarantine", "/batches"} {
			alice.do("GET", "/v1/projects/"+pid+"/sources/"+sid+p, nil, 200)
		}
	}
	jobs := alice.do("GET", "/v1/projects/"+pid+"/jobs", nil, 200)["items"].([]any)
	for _, j := range jobs {
		alice.do("GET", "/v1/jobs/"+j.(map[string]any)["id"].(string), nil, 200)
	}
	for _, p := range []string{"/v1/ops/doctor", "/v1/ops/connector-health", "/v1/ops/worker-pools"} {
		root.do("GET", p, nil, 200)
	}
	_, metrics := anon.raw("GET", "/metrics", nil)
	if !strings.Contains(string(metrics), "# TYPE") {
		t.Fatalf("metrics endpoint served no metrics: %.200s", metrics)
	}

	// A failing read must not echo the credential either: the ERP now refuses the token.
	t.Setenv(secretEnv, canary+"-rotated")
	before := refused.Load()
	alice.raw("POST", "/v1/projects/"+pid+"/sources/"+sids[0]+"/snapshot", map[string]any{"max_pages": 1})
	if refused.Load() == before {
		t.Fatal("the refused read never reached the ERP")
	}
	alice.raw("GET", "/v1/projects/"+pid+"/sources/"+sids[0]+"/gaps", nil)
	alice.raw("GET", "/v1/projects/"+pid+"/jobs", nil)
	needles = append(needles, canary+"-rotated")

	check := func(where, s string) {
		t.Helper()
		for _, n := range needles {
			if strings.Contains(s, n) {
				i := strings.Index(s, n)
				t.Errorf("canary leaked into %s: ...%s...", where, s[max(0, i-120):min(len(s), i+len(n)+40)])
				return
			}
		}
	}
	for _, s := range seen {
		check("API response "+strings.SplitN(s, "\n", 2)[0], s)
	}
	check("metrics", string(metrics))
	if logs.String() == "" {
		t.Fatal("no log lines were captured: the log check would prove nothing")
	}
	check("logs", logs.String())
	prompts, _ := json.Marshal(ai.got)
	check("AI requests", string(prompts))
	check("bundle (raw)", string(bundle))
	zr, err := zip.NewReader(bytes.NewReader(bundle), int64(len(bundle)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		check("bundle entry "+f.Name, string(b))
	}
	// Nothing the platform persisted (metadata, ledger, CAS, audit, keys) holds the value.
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() == "LOCK" {
			return nil // holds only the process id; Windows refuses reads while the store holds it
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		check("stored file "+filepath.ToSlash(strings.TrimPrefix(p, dir)), string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(seen, func(s string) bool { return strings.Contains(s, "env://"+secretEnv) }) {
		t.Fatal("the source's secret reference is expected in responses (only the value is secret)")
	}
}
