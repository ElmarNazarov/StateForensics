package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/lab/sdk"
)

// storeFakeRunner answers plugin requests in process, so the host's envelope, retry and
// contract checks can be exercised without compiling a WebAssembly module.
type storeFakeRunner struct {
	handle func(req Request) Response
	raw    func(req Request) []byte // overrides handle when set
	err    error
	calls  atomic.Int32
}

func (r *storeFakeRunner) Name() string { return "fake" }

func (r *storeFakeRunner) Exec(_ context.Context, spec ExecSpec) ([]byte, ExecInfo, error) {
	r.calls.Add(1)
	info := ExecInfo{Runner: "fake", Closed: true}
	if r.err != nil {
		return nil, info, r.err
	}
	var req Request
	if err := json.Unmarshal(spec.Stdin, &req); err != nil {
		return nil, info, err
	}
	if r.raw != nil {
		return r.raw(req), info, nil
	}
	b, _ := json.Marshal(r.handle(req))
	return b, info, nil
}

func storeOK(req Request, out any) Response {
	b, _ := json.Marshal(out)
	return Response{Protocol: Protocol, Contract: req.Contract, RequestID: req.RequestID, Output: b}
}

func storeRefuse(req Request, code string) Response {
	return Response{Protocol: Protocol, Contract: req.Contract, RequestID: req.RequestID, Error: &ResponseError{Code: code}}
}

// storeLabPlugin is a well-behaved lab-adapter plugin: it describes itself, refuses unknown
// operations, contracts and actions, and sets the entity's status from the params.
func storeLabPlugin(m domain.PluginManifest) func(Request) Response {
	return func(req Request) Response {
		if req.Contract != m.Contract {
			return storeRefuse(req, "CONTRACT_MISMATCH")
		}
		switch req.Op {
		case OpDescribe:
			return storeOK(req, DescribeOutput{Name: m.Name, Version: m.Version, Protocol: Protocol, Contracts: []string{m.Contract}, Actions: m.Actions, EntityTypes: m.EntityTypes})
		case OpApply:
			var in LabActionInput
			if err := json.Unmarshal(req.Input, &in); err != nil {
				return storeRefuse(req, "INVALID_INPUT")
			}
			if len(m.Actions) == 0 || in.Adapter != m.Actions[0] {
				return storeRefuse(req, "UNSUPPORTED")
			}
			var ent map[string]any
			_ = json.Unmarshal(in.Entity, &ent)
			if ent == nil {
				ent = map[string]any{"logical_id": in.LogicalID}
			}
			ent["status"] = in.Params["status"]
			e, _ := json.Marshal(ent)
			return storeOK(req, LabActionOutput{Applied: true, Entity: e, Outbound: []LabOutbound{{Channel: "mail", Target: "mock://outbox", Mocked: true}}, Log: []string{"set"}})
		}
		return storeRefuse(req, "UNSUPPORTED")
	}
}

// storeInstall writes a fake artifact (and optional fixtures) for a manifest of kind.
func storeInstall(t *testing.T, kind string, fixtures []byte) (*Host, domain.PluginManifest, *storeFakeRunner) {
	t.Helper()
	dir := t.TempDir()
	bin := []byte("fake plugin artifact")
	m := domain.PluginManifest{Name: "fake-" + strings.ReplaceAll(kind, "-", ""), Version: "1.0.0", Kind: kind, Digest: Digest(bin), License: "MIT",
		Entrypoint: "plugin.wasm", Contract: ContractFor[kind], Protocol: Protocol}
	if kind == KindLabAdapter {
		m.Actions = []string{"set_status@1"}
	} else {
		m.EntityTypes = []string{"order"}
	}
	pd := filepath.Join(dir, m.Name, m.Version)
	if err := os.MkdirAll(pd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pd, "plugin.wasm"), bin, 0o644); err != nil {
		t.Fatal(err)
	}
	if fixtures != nil {
		if err := os.WriteFile(filepath.Join(pd, "conformance.json"), fixtures, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r := &storeFakeRunner{handle: storeLabPlugin(m)}
	return &Host{Dir: dir, Runner: r}, m, r
}

func storeCode(err error) string {
	if e, ok := AsError(err); ok {
		return e.Code
	}
	return ""
}

// The host validates every response envelope (SF-FR-37): protocol, request id, exactly one of
// output and error, known refusal codes and the request's contract.
func TestStorePluginEnvelopeChecks(t *testing.T) {
	h, m, r := storeInstall(t, KindLabAdapter, nil)
	ctx := context.Background()
	boom := errors.New("sandbox failed")
	cases := []struct {
		name    string
		raw     func(Request) []byte
		handle  func(Request) Response
		err     error
		want    string
		refusal string
	}{
		{name: "runner error", err: boom},
		{name: "not json", raw: func(Request) []byte { return []byte("hello") }, want: CodeContract},
		{name: "trailing data", raw: func(req Request) []byte {
			b, _ := json.Marshal(storeOK(req, map[string]any{}))
			return append(b, []byte(" {}")...)
		}, want: CodeContract},
		{name: "protocol", handle: func(req Request) Response { r := storeOK(req, 1); r.Protocol = "sf-plugin/0"; return r }, want: CodeContract},
		{name: "request id", handle: func(req Request) Response { r := storeOK(req, 1); r.RequestID = "other"; return r }, want: CodeContract},
		{name: "both", handle: func(req Request) Response { r := storeOK(req, 1); r.Error = &ResponseError{Code: "CONFLICT"}; return r }, want: CodeContract},
		{name: "neither", handle: func(req Request) Response {
			return Response{Protocol: Protocol, Contract: req.Contract, RequestID: req.RequestID}
		}, want: CodeContract},
		{name: "unknown refusal", handle: func(req Request) Response { return storeRefuse(req, "NOPE") }, want: CodeContract},
		{name: "contract", handle: func(req Request) Response { r := storeOK(req, 1); r.Contract = "sf.other/v1"; return r }, want: CodeContract},
		{name: "typed refusal", handle: func(req Request) Response { return storeRefuse(req, "CONFLICT") }, refusal: "CONFLICT"},
		{name: "ok", handle: func(req Request) Response { return storeOK(req, map[string]int{"a": 1}) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r.raw, r.handle, r.err = c.raw, c.handle, c.err
			resp, info, err := h.CallRaw(ctx, m, Request{Contract: m.Contract, Op: OpApply})
			switch {
			case c.err != nil:
				if !errors.Is(err, c.err) {
					t.Fatalf("runner error must pass through, got %v", err)
				}
			case c.want != "":
				if storeCode(err) != c.want {
					t.Fatalf("want %s, got %v", c.want, err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if c.refusal != "" && (resp.Error == nil || resp.Error.Code != c.refusal) {
					t.Fatalf("refusal: %+v", resp.Error)
				}
				if !info.Closed {
					t.Fatal("run info must be passed on")
				}
			}
		})
	}
}

// Nothing runs unless the host is configured, the manifest grants no capability and the
// installed artifact is a regular, unswapped file inside the plugin directory.
func TestStorePluginLoadRefusals(t *testing.T) {
	h, m, r := storeInstall(t, KindLabAdapter, nil)
	ctx := context.Background()
	call := func(h *Host, m domain.PluginManifest) error {
		_, _, err := h.CallRaw(ctx, m, Request{Contract: m.Contract, Op: OpDescribe})
		return err
	}
	if err := call(&Host{Dir: h.Dir}, m); storeCode(err) != CodeSandbox {
		t.Fatalf("no runner: %v", err)
	}
	if _, err := (&Host{Runner: r}).LoadArtifact(m); storeCode(err) != CodeSandbox {
		t.Fatalf("no plugin dir: %v", err)
	}
	withCap := m
	withCap.Capabilities = []string{"network"}
	if err := call(h, withCap); storeCode(err) != CodeNotGrantable {
		t.Fatalf("capability: %v", err)
	}
	badName := m
	badName.Name = "Bad Name"
	if err := call(h, badName); storeCode(err) != CodeInvalidManifest {
		t.Fatalf("invalid name: %v", err)
	}
	badEntry := m
	badEntry.Entrypoint = "../escape.wasm"
	if err := call(h, badEntry); storeCode(err) != CodeArtifact {
		t.Fatalf("traversal: %v", err)
	}
	missing := m
	missing.Entrypoint = "missing.wasm"
	if err := call(h, missing); storeCode(err) != CodeArtifact {
		t.Fatalf("missing artifact: %v", err)
	}
	pd := filepath.Join(h.Dir, m.Name, m.Version)
	if err := os.Mkdir(filepath.Join(pd, "sub.wasm"), 0o755); err != nil {
		t.Fatal(err)
	}
	dirEntry := m
	dirEntry.Entrypoint = "sub.wasm"
	if err := call(h, dirEntry); storeCode(err) != CodeArtifact || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("directory entrypoint: %v", err)
	}
	// Creating the link needs privileges on some Windows hosts, and Wine cannot read back
	// links it creates: the case runs wherever the link exists and is readable as a link.
	link := filepath.Join(pd, "link.wasm")
	if err := os.Symlink(filepath.Join(pd, "plugin.wasm"), link); err != nil {
		t.Logf("symlink case skipped: %v", err)
	} else if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Logf("symlink case skipped: the link cannot be read back here (%v)", err)
	} else {
		linked := m
		linked.Entrypoint = "link.wasm"
		if err := call(h, linked); storeCode(err) != CodeArtifact || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("symlinked entrypoint: %v", err)
		}
	}
	if _, err := h.readInstalled(m, "plugin.wasm", 4); storeCode(err) != CodeArtifact || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("oversized artifact: %v", err)
	}
	if r.calls.Load() != 0 {
		t.Fatalf("refused loads must not run the plugin (%d runs)", r.calls.Load())
	}
}

// Call retries RETRYABLE refusals within the manifest's retry budget and decodes the typed
// output strictly; Transform and ApplyLabAction check the plugin kind and the output contract.
func TestStorePluginCallRetriesAndTypedOutput(t *testing.T) {
	h, m, r := storeInstall(t, KindLabAdapter, nil)
	ctx := context.Background()
	m.Limits.MaxRetries = 2
	if EffectiveLimits(m).MaxRetries != 2 {
		t.Fatalf("limits: %+v", EffectiveLimits(m))
	}
	attempts := 0
	r.handle = func(req Request) Response {
		attempts++
		if req.Attempt < 3 {
			return storeRefuse(req, "RETRYABLE")
		}
		return storeOK(req, map[string]int{"n": req.Attempt})
	}
	var out struct {
		N int `json:"n"`
	}
	if err := h.Call(ctx, m, OpApply, map[string]string{}, &out); err != nil || out.N != 3 || attempts != 3 {
		t.Fatalf("retried call: %+v attempts=%d %v", out, attempts, err)
	}
	r.handle = func(req Request) Response { return storeRefuse(req, "RETRYABLE") }
	if err := h.Call(ctx, m, OpApply, map[string]string{}, &out); storeCode(err) != CodeRefused {
		t.Fatalf("exhausted retries: %v", err)
	} else if pe, _ := AsError(err); pe.PluginCode != "RETRYABLE" || !strings.Contains(pe.Error(), "(RETRYABLE)") {
		t.Fatalf("refusal detail: %v", pe)
	}
	r.handle = func(req Request) Response { return storeOK(req, map[string]int{"unexpected": 1}) }
	if err := h.Call(ctx, m, OpApply, map[string]string{}, &out); storeCode(err) != CodeContract {
		t.Fatalf("unknown output field: %v", err)
	}
	if err := h.Call(ctx, m, OpApply, map[string]any{"c": make(chan int)}, &out); storeCode(err) != CodeContract {
		t.Fatalf("unencodable input: %v", err)
	}
	r.err = errors.New("sandbox failed")
	if err := h.Call(ctx, m, OpApply, map[string]string{}, &out); err == nil {
		t.Fatal("runner failure must be returned")
	}
	if _, err := h.ApplyLabAction(ctx, m, LabActionInput{}); err == nil {
		t.Fatal("ApplyLabAction must return the runner failure")
	}
	r.err = nil

	in := LabActionInput{Adapter: "set_status@1", LogicalID: "o1", Params: map[string]string{"status": "X"}, Entity: json.RawMessage(`{"logical_id":"o1"}`)}
	r.handle = func(req Request) Response {
		return storeOK(req, LabActionOutput{Applied: true, Entity: json.RawMessage(`{"logical_id":"o2"}`)})
	}
	if _, err := h.ApplyLabAction(ctx, m, in); storeCode(err) != CodeContract {
		t.Fatalf("changed logical id: %v", err)
	}
	if _, err := h.Transform(ctx, m, TransformInput{}); storeCode(err) != CodePolicy {
		t.Fatalf("transform on a lab adapter: %v", err)
	}
	ht, mt, rt := storeInstall(t, KindTransform, nil)
	if _, err := ht.ApplyLabAction(ctx, mt, in); storeCode(err) != CodePolicy {
		t.Fatalf("lab action on a transform: %v", err)
	}
	rt.handle = func(req Request) Response {
		return storeOK(req, TransformOutput{Records: []TransformRecord{{Index: 9}}})
	}
	if _, err := ht.Transform(ctx, mt, TransformInput{EntityType: "order", Records: []TransformRecord{{Index: 0}}}); storeCode(err) != CodeContract {
		t.Fatalf("unanswered record: %v", err)
	}
	if got := (&Error{Code: CodeTimeout, Message: "slow"}).Error(); got != "TIMEOUT: slow" {
		t.Fatalf("Error(): %q", got)
	}
}

func storeStr(s string) *string { return &s }

// Typed output contracts: every input record answered once with canonical, bounded fields;
// lab actions keep the entity, mock every outbound effect and bound their logs.
func TestStorePluginOutputValidation(t *testing.T) {
	in := TransformInput{CanonicalFields: []string{"qty"}, Records: []TransformRecord{{Index: 0}, {Index: 1}}}
	big := strings.Repeat("x", maxFieldValue+1)
	for _, c := range []struct {
		name string
		out  TransformOutput
		want string
	}{
		{"ok", TransformOutput{Records: []TransformRecord{{Index: 0, Fields: map[string]*string{"qty": storeStr("1")}}}, Rejects: []TransformReject{{Index: 1, Reason: "bad_row"}}}, ""},
		{"twice", TransformOutput{Records: []TransformRecord{{Index: 0}, {Index: 0}}}, "answered twice"},
		{"field", TransformOutput{Records: []TransformRecord{{Index: 0, Fields: map[string]*string{"secret": nil}}, {Index: 1}}}, "not a canonical field"},
		{"large", TransformOutput{Records: []TransformRecord{{Index: 0, Fields: map[string]*string{"qty": &big}}, {Index: 1}}}, "too large"},
		{"reject twice", TransformOutput{Records: []TransformRecord{{Index: 0}}, Rejects: []TransformReject{{Index: 0, Reason: "x"}}}, "reject index"},
		{"reason", TransformOutput{Records: []TransformRecord{{Index: 0}}, Rejects: []TransformReject{{Index: 1, Reason: "Bad Reason"}}}, "reason must match"},
		{"missing", TransformOutput{Records: []TransformRecord{{Index: 0}}}, "not answered"},
	} {
		err := ValidateTransformOutput(in, c.out)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("transform %s: %v", c.name, err)
		}
	}
	lin := LabActionInput{LogicalID: "o1"}
	ent := json.RawMessage(`{"logical_id":"o1"}`)
	many := make([]LabOutbound, 33)
	logs := make([]string, 51)
	for _, c := range []struct {
		name string
		out  LabActionOutput
		want string
	}{
		{"ok", LabActionOutput{Entity: ent, Outbound: []LabOutbound{{Channel: "mail", Target: "mock://x", Mocked: true}}, Log: []string{"ok"}}, ""},
		{"not object", LabActionOutput{Entity: json.RawMessage(`[1]`)}, "JSON object"},
		{"id", LabActionOutput{Entity: json.RawMessage(`{"logical_id":"o2"}`)}, "must stay"},
		{"too many outbound", LabActionOutput{Entity: ent, Outbound: many}, "too many outbound"},
		{"real target", LabActionOutput{Entity: ent, Outbound: []LabOutbound{{Channel: "mail", Target: "smtp://x", Mocked: true}}}, "not a mocked"},
		{"channel", LabActionOutput{Entity: ent, Outbound: []LabOutbound{{Channel: "Mail!", Target: "mock://x", Mocked: true}}}, "channel"},
		{"too many logs", LabActionOutput{Entity: ent, Log: logs}, "too many log"},
		{"long log", LabActionOutput{Entity: ent, Log: []string{strings.Repeat("l", 201)}}, "too long"},
	} {
		err := ValidateLabActionOutput(lin, c.out)
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("lab %s: %v", c.name, err)
		}
	}
}

// SPDX expressions (SPDX spec Annex D): ids from the accepted list, AND/OR, parentheses and
// accepted WITH exceptions; anything else is refused.
func TestStorePluginSPDXExpressions(t *testing.T) {
	for expr, ok := range map[string]bool{
		"MIT":                           true,
		"MIT OR Apache-2.0":             true,
		"(MIT AND BSD-3-Clause) OR ISC": true,
		"MIT\tOR\tISC":                  true,
		"GPL-2.0-only WITH Classpath-exception-2.0": true,
		"":                                    false,
		"MIT WITH Made-Up-exception":          false,
		"(MIT":                                false,
		"MIT)":                                false,
		"MIT AND":                             false,
		"MIT OR (ISC AND":                     false,
		"MIT OR Proprietary":                  false,
		strings.Repeat("MIT OR ", 40) + "MIT": false,
	} {
		if err := ValidateSPDX(expr); (err == nil) != ok {
			t.Errorf("%q: ok=%v, got %v", expr, ok, err)
		}
	}
}

// The registration preflight refuses manifests outside the host's contract.
func TestStorePluginManifestPreflight(t *testing.T) {
	base := domain.PluginManifest{Name: "lab-x", Version: "1.0.0", Kind: KindLabAdapter, Digest: Digest([]byte("x")), License: "MIT",
		Entrypoint: "plugin.wasm", Contract: ContractLabAction, Protocol: Protocol, Actions: []string{"set_status@1"}}
	if err := ValidateManifest(base); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*domain.PluginManifest){
		"unknown kind":   func(m *domain.PluginManifest) { m.Kind = "exporter" },
		"lab with types": func(m *domain.PluginManifest) { m.EntityTypes = []string{"order"} },
		"bad action":     func(m *domain.PluginManifest) { m.Actions = []string{"no-version"} },
		"bad project":    func(m *domain.PluginManifest) { m.Projects = []string{"a/b"} },
		"empty project":  func(m *domain.PluginManifest) { m.Projects = []string{""} },
		"transform bad type": func(m *domain.PluginManifest) {
			m.Kind, m.Contract, m.Actions, m.EntityTypes = KindTransform, ContractTransform, nil, []string{"Order"}
		},
		"transform w/ action": func(m *domain.PluginManifest) { m.Kind, m.Contract = KindTransform, ContractTransform },
	} {
		m := base
		mut(&m)
		if err := ValidateManifest(m); storeCode(err) != CodeInvalidManifest {
			t.Errorf("%s: want INVALID_MANIFEST, got %v", name, err)
		}
	}
}

var storeLabSecret = []byte("synthetic-lab-secret-0123456789")

// storeLabRequest calls the profile as the runner does: signed for project p1, trial t1
// (run ids start with "t1-"), or unsigned when signed is false.
func storeLabRequest(t *testing.T, p *LabProfile, method, path, body string, signed bool) (int, map[string]any) {
	t.Helper()
	return storeLabRequestAs(t, p, "p1", method, path, body, signed)
}

func storeLabRequestAs(t *testing.T, p *LabProfile, project, method, path, body string, signed bool) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if signed {
		req.Header.Set(sdk.HeaderProject, project)
		req.Header.Set(sdk.HeaderTrial, "t1")
		req.Header.Set("Authorization", "Bearer "+sdk.Sign(storeLabSecret, project, "t1"))
	}
	p.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// The plugin-lab@1 profile validates every request and maps plugin outcomes to the lab
// protocol's status codes; it never applies a direct state mutation (SF-FR-37). Every call
// but the handshake needs the per-trial signature, and a run is visible only to its project.
func TestStorePluginLabProfileProtocol(t *testing.T) {
	h, m, r := storeInstall(t, KindLabAdapter, nil)
	p := &LabProfile{Host: h, MaxRuns: 1, Secret: storeLabSecret, Resolve: func(_ context.Context, _, adapter string) (domain.PluginManifest, error) {
		if adapter != "set_status@1" {
			return domain.PluginManifest{}, errors.New("unknown")
		}
		return m, nil
	}}
	req := func(method, path, body string) (int, map[string]any) {
		return storeLabRequest(t, p, method, path, body, true)
	}
	const ent = "order:lab-00000000000000a1"
	if c, out := storeLabRequest(t, p, "GET", "/v1/lab/profile", "", false); c != 200 || out["profile"] != LabProfileName || out["auth"] != sdk.AuthScheme {
		t.Fatalf("profile: %d %v", c, out)
	}
	for _, c := range []struct {
		method, path, body string
		status             int
		code               string
	}{
		{"GET", "/v1/lab/t1-unknown/path/here", "", 404, "NOT_FOUND"},
		{"POST", "/v1/lab/t1-" + strings.Repeat("r", 118) + "/reset", "{}", 404, "NOT_FOUND"},
		{"POST", "/v1/lab/bad.id/reset", "{}", 404, "NOT_FOUND"},
		{"POST", "/v1/lab/t1-run1/reset", "{", 400, "INVALID_INPUT"},
		{"POST", "/v1/lab/t1-run1/reset", `{"entities":[{"status":"X"}]}`, 400, "INVALID_INPUT"},
		{"POST", "/v1/lab/t1-run1/reset", `{"entities":[{"logical_id":"o1"}]}`, 400, "INVALID_INPUT"},
		{"POST", "/v1/lab/other-run1/reset", `{"entities":[]}`, 401, "UNAUTHENTICATED"},
		{"GET", "/v1/lab/t1-run1/state", "", 404, "NOT_FOUND"},
	} {
		if s, out := req(c.method, c.path, c.body); s != c.status || out["code"] != c.code {
			t.Errorf("%s %s: %d %v", c.method, c.path, s, out)
		}
	}
	reset := `{"entities":[{"logical_id":"` + ent + `","status":"NEW"},{"logical_id":"` + ent + `","status":"NEW"}]}`
	if c, out := storeLabRequest(t, p, "POST", "/v1/lab/t1-run1/reset", reset, false); c != 401 || out["code"] != "UNAUTHENTICATED" {
		t.Fatalf("unsigned reset: %d %v", c, out)
	}
	if c, out := req("POST", "/v1/lab/t1-run1/reset", reset); c != 200 || out["entities"] != float64(2) {
		t.Fatalf("reset: %d %v", c, out)
	}
	if c, out := req("POST", "/v1/lab/t1-run2/reset", `{"entities":[]}`); c != 429 || out["code"] != "RESOURCE_LIMIT" {
		t.Fatalf("run limit: %d %v", c, out)
	}
	if c, out := storeLabRequestAs(t, p, "p2", "GET", "/v1/lab/t1-run1/state", "", true); c != 404 || out["code"] != "NOT_FOUND" {
		t.Fatalf("another project's run: %d %v", c, out)
	}
	act := `{"logical_id":"` + ent + `","params":{"status":"SHIPPED"},"idempotency_key":"k1"}`
	for _, c := range []struct {
		path, body string
		status     int
		code       string
	}{
		{"/v1/lab/t1-run1/actions/set_status@1", "{", 400, "INVALID_INPUT"},
		{"/v1/lab/t1-run1/actions/direct_write@1", act, 403, "POLICY_DENIED"},
		{"/v1/lab/t1-run1/actions/other@1", act, 404, "UNSUPPORTED"},
		{"/v1/lab/t1-run9/actions/set_status@1", act, 404, "NOT_FOUND"},
		{"/v1/lab/t1-run1/actions/set_status@1", `{"logical_id":"order:lab-00000000000000a9"}`, 409, "CONFLICT"},
		{"/v1/lab/t1-run1/actions/set_status@1", `{"logical_id":"` + ent + `","after":["k0"]}`, 409, "CONFLICT"},
		{"/v1/lab/t1-run1/actions/set_status@1", `{"logical_id":"` + ent + `","precondition_digest":"sha256:00"}`, 409, "CONFLICT"},
	} {
		if s, out := req("POST", c.path, c.body); s != c.status || out["code"] != c.code {
			t.Errorf("POST %s %s: %d %v", c.path, c.body, s, out)
		}
	}
	// Plugin outcomes.
	for _, c := range []struct {
		name   string
		handle func(Request) Response
		err    error
		status int
		code   string
	}{
		{"policy", func(req Request) Response { return storeRefuse(req, "POLICY_DENIED") }, nil, 403, "POLICY_DENIED"},
		{"conflict", func(req Request) Response { return storeRefuse(req, "CONFLICT") }, nil, 409, "CONFLICT"},
		{"invalid", func(req Request) Response { return storeRefuse(req, "INVALID_INPUT") }, nil, 400, "INVALID_INPUT"},
		{"contract", func(req Request) Response { r := storeOK(req, 1); r.Protocol = "x"; return r }, nil, 502, CodeContract},
		{"crash", nil, errors.New("sandbox failed"), 502, "PLUGIN_ERROR"},
	} {
		r.handle, r.err = c.handle, c.err
		if s, out := req("POST", "/v1/lab/t1-run1/actions/set_status@1", `{"logical_id":"`+ent+`"}`); s != c.status || out["code"] != c.code {
			t.Errorf("%s: %d %v", c.name, s, out)
		}
	}
	r.handle, r.err = storeLabPlugin(m), nil
	if c, out := req("POST", "/v1/lab/t1-run1/actions/set_status@1", act); c != 200 || out["applied"] != true {
		t.Fatalf("apply: %d %v", c, out)
	}
	c, out := req("GET", "/v1/lab/t1-run1/state", "")
	if c != 200 || out["ledger"].(map[string]any)["k1"] != float64(1) || len(out["outbound"].([]any)) != 1 || len(out["entities"].([]any)) != 1 {
		t.Fatalf("state: %d %v", c, out)
	}
	if c, _ := storeLabRequestAs(t, p, "p2", "DELETE", "/v1/lab/t1-run1", "", true); c != 204 {
		t.Fatalf("delete by another project: %d", c)
	}
	if c, _ := req("GET", "/v1/lab/t1-run1/state", ""); c != 200 {
		t.Fatalf("another project must not delete the run: %d", c)
	}
	if c, _ := req("DELETE", "/v1/lab/t1-run1", ""); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	if c, _ := req("GET", "/v1/lab/t1-run1/state", ""); c != 404 {
		t.Fatalf("deleted run state: %d", c)
	}
}

func storeLabFixtures(expectStatus string) []byte {
	in := LabActionInput{Adapter: "set_status@1", LogicalID: "o1", Params: map[string]string{"status": "SHIPPED"}, IdempotencyKey: "k1", Entity: json.RawMessage(`{"logical_id":"o1"}`), AppliedKeys: []string{}}
	exp := LabActionOutput{Applied: true, Entity: json.RawMessage(`{"logical_id":"o1","status":"` + expectStatus + `"}`), Outbound: []LabOutbound{{Channel: "mail", Target: "mock://outbox", Mocked: true}}, Log: []string{"set"}}
	ib, _ := json.Marshal(in)
	eb, _ := json.Marshal(exp)
	b, _ := json.Marshal(Fixtures{Cases: []FixtureCase{{Name: "ship", Input: ib, Expect: eb}}})
	return b
}

func storeCase(res domain.PluginConformance, name string) domain.PluginConformanceCase {
	for _, c := range res.Cases {
		if c.Name == name {
			return c
		}
	}
	return domain.PluginConformanceCase{}
}

// The contract suite (spec §17.2) passes a well-behaved lab adapter reproducibly and records
// each failed case of a misbehaving one; unusable fixtures are refused up front.
func TestStorePluginConformanceSuite(t *testing.T) {
	ctx := context.Background()
	h, m, r := storeInstall(t, KindLabAdapter, storeLabFixtures("SHIPPED"))
	var observed atomic.Int32
	h.Observe = func(ExecInfo) { observed.Add(1) }
	res, err := RunSuite(ctx, h, m)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Passed || len(res.Cases) != len(SuiteCases) || res.Runner != "fake" || observed.Load() == 0 {
		t.Fatalf("suite: %+v", res)
	}
	again, err := RunSuite(ctx, h, m)
	if err != nil || again.Digest != res.Digest {
		t.Fatalf("suite digest must be reproducible: %s vs %s (%v)", res.Digest, again.Digest, err)
	}

	// A plugin that refuses to describe itself and answers wrongly fails those cases.
	r.handle = func(req Request) Response {
		if req.Op == OpDescribe {
			return storeRefuse(req, "UNSUPPORTED")
		}
		return storeLabPlugin(m)(req)
	}
	hb, mb, rb := storeInstall(t, KindLabAdapter, storeLabFixtures("OTHER"))
	rb.handle = r.handle
	bad, err := RunSuite(ctx, hb, mb)
	if err != nil {
		t.Fatal(err)
	}
	if bad.Passed || storeCase(bad, CasePreflight).Passed || storeCase(bad, CaseNormal).Passed || !strings.Contains(storeCase(bad, CaseNormal).Detail, "differs") {
		t.Fatalf("misbehaving plugin: %+v", bad.Cases)
	}
	// A plugin that refuses the golden request fails the normal case with the refusal.
	rb.handle = func(req Request) Response { return storeRefuse(req, "INVALID_INPUT") }
	if refused, err := RunSuite(ctx, hb, mb); err != nil || storeCase(refused, CaseNormal).Passed {
		t.Fatalf("refusing plugin: %+v %v", refused.Cases, err)
	}

	if _, err := RunSuite(ctx, &Host{Dir: h.Dir}, m); storeCode(err) != CodeSandbox {
		t.Fatalf("no runner: %v", err)
	}
	tampered := m
	tampered.Digest = Digest([]byte("other"))
	if _, err := RunSuite(ctx, h, tampered); storeCode(err) != CodeDigest {
		t.Fatalf("digest mismatch: %v", err)
	}
	hn, mn, _ := storeInstall(t, KindLabAdapter, nil)
	if _, err := RunSuite(ctx, hn, mn); storeCode(err) != CodeArtifact {
		t.Fatalf("missing fixtures: %v", err)
	}
	he, me, _ := storeInstall(t, KindLabAdapter, []byte(`{"cases":[]}`))
	if _, err := RunSuite(ctx, he, me); storeCode(err) != CodeArtifact {
		t.Fatalf("empty fixtures: %v", err)
	}
}

// callValidated checks golden requests against the manifest and the typed contract for both
// contracts before comparing outputs.
func TestStorePluginGoldenRequestValidation(t *testing.T) {
	ctx := context.Background()
	ht, mt, rt := storeInstall(t, KindTransform, nil)
	good := json.RawMessage(`{"source":"erp","entity_type":"order","canonical_fields":["qty"],"records":[{"index":0,"fields":{"qty":"1"}}]}`)
	rt.handle = func(req Request) Response {
		return storeOK(req, TransformOutput{Records: []TransformRecord{{Index: 0, Fields: map[string]*string{"qty": storeStr("1")}}}, Rejects: []TransformReject{}})
	}
	if out, err := callValidated(ctx, ht, mt, good, 1); err != nil || !strings.Contains(string(out), `"qty":"1"`) {
		t.Fatalf("golden transform: %s %v", out, err)
	}
	if _, err := callValidated(ctx, ht, mt, json.RawMessage(`{"bogus":1}`), 1); err == nil || !strings.Contains(err.Error(), "fixture input") {
		t.Fatalf("invalid transform fixture: %v", err)
	}
	if _, err := callValidated(ctx, ht, mt, json.RawMessage(`{"entity_type":"invoice","records":[]}`), 1); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared entity type: %v", err)
	}
	rt.handle = func(req Request) Response { return storeOK(req, map[string]int{"extra": 1}) }
	if _, err := callValidated(ctx, ht, mt, good, 1); storeCode(err) != CodeContract {
		t.Fatalf("undecodable transform output: %v", err)
	}
	rt.handle = func(req Request) Response { return storeOK(req, TransformOutput{}) }
	if _, err := callValidated(ctx, ht, mt, good, 1); storeCode(err) != CodeContract {
		t.Fatalf("incomplete transform output: %v", err)
	}

	hl, ml, rl := storeInstall(t, KindLabAdapter, nil)
	rl.handle = func(req Request) Response {
		return storeOK(req, LabActionOutput{Entity: json.RawMessage(`{"logical_id":"o1"}`)})
	}
	if _, err := callValidated(ctx, hl, ml, json.RawMessage(`{"bogus":1}`), 1); err == nil || !strings.Contains(err.Error(), "fixture input") {
		t.Fatalf("invalid lab fixture: %v", err)
	}
	if _, err := callValidated(ctx, hl, ml, json.RawMessage(`{"adapter":"other@1","logical_id":"o1","entity":{"logical_id":"o1"}}`), 1); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared action: %v", err)
	}
	rl.handle = func(req Request) Response { return storeOK(req, map[string]int{"extra": 1}) }
	labIn := json.RawMessage(`{"adapter":"set_status@1","logical_id":"o1","entity":{"logical_id":"o1"}}`)
	if _, err := callValidated(ctx, hl, ml, labIn, 1); storeCode(err) != CodeContract {
		t.Fatalf("undecodable lab output: %v", err)
	}
	rl.handle = func(req Request) Response { return storeOK(req, LabActionOutput{Entity: json.RawMessage(`{}`)}) }
	if _, err := callValidated(ctx, hl, ml, labIn, 1); storeCode(err) != CodeContract {
		t.Fatalf("invalid lab output: %v", err)
	}
	odd := ml
	odd.Contract = "sf.other/v1"
	rl.handle = func(req Request) Response { return storeOK(req, map[string]int{}) }
	if _, err := callValidated(ctx, hl, odd, labIn, 1); storeCode(err) != CodeContract {
		t.Fatalf("unsupported contract: %v", err)
	}
	// Helpers: a non-object golden input still yields a denied request; canonical keeps
	// invalid JSON as is.
	if got := string(deniedInput(mt, json.RawMessage(`[1]`))); got != `{"entity_type":"sf_conformance_undeclared"}` {
		t.Fatalf("denied input: %s", got)
	}
	if errCode(Response{}) != "none" || string(canonical([]byte("{"))) != "{" {
		t.Fatal("errCode/canonical")
	}
}

// Sandbox helpers: error lines are cut to one bounded line, stderr capture truncates
// silently, and a non-positive sleep does not move the virtual clock.
func TestStorePluginSandboxHelpers(t *testing.T) {
	if got := firstLine("first\nsecond"); got != "first" {
		t.Fatalf("firstLine: %q", got)
	}
	if got := firstLine(strings.Repeat("a", 300)); len(got) != 200 {
		t.Fatalf("firstLine length: %d", len(got))
	}
	w := &capWriter{max: 4, truncate: true}
	if n, err := w.Write([]byte("abcdef")); n != 6 || err != nil || w.buf.String() != "abcd" {
		t.Fatalf("truncating write: %d %v %q", n, err, w.buf.String())
	}
	if n, err := w.Write([]byte("gh")); n != 2 || err != nil || w.buf.String() != "abcd" {
		t.Fatalf("write past the cap: %d %v %q", n, err, w.buf.String())
	}
	var c virtualClock
	c.sleep(0)
	c.sleep(-5)
	if c.ns != 0 {
		t.Fatalf("clock moved: %d", c.ns)
	}
	if err := decodeStrict([]byte(`{"a":1} {"b":2}`), &map[string]int{}); err == nil {
		t.Fatal("trailing data must be refused")
	}
}

// The WebAssembly runner refuses modules that are not WASI commands or import memory, before
// anything runs, and applies default quotas when none are given.
func TestStorePluginWasmRefusesNonCommandModules(t *testing.T) {
	r := &WasmRunner{}
	header := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	if _, info, err := r.Exec(context.Background(), ExecSpec{Binary: header}); storeCode(err) != CodeArtifact || !strings.Contains(err.Error(), "_start") || !info.Closed {
		t.Fatalf("module without _start: %v %+v", err, info)
	}
	// (module (import "env" "m" (memory 1)))
	importsMemory := append(bytes.Clone(header), 0x02, 0x0a, 0x01, 0x03, 'e', 'n', 'v', 0x01, 'm', 0x02, 0x00, 0x01)
	if _, _, err := r.Exec(context.Background(), ExecSpec{Binary: importsMemory}); storeCode(err) != CodePolicy || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("module importing memory: %v", err)
	}
	_ = http.MethodGet
}
