package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// Suite is the contract-suite version recorded in every result and its digest.
const Suite = "sf-plugin-conformance/1"

// Fixtures is a plugin's conformance.json: golden requests for the normal case. The plugin
// author ships them next to the entrypoint; their digest is part of the suite result.
type Fixtures struct {
	Cases []FixtureCase `json:"cases"`
}

type FixtureCase struct {
	Name   string          `json:"name"`
	Input  json.RawMessage `json:"input"`
	Expect json.RawMessage `json:"expect"`
}

// Case names of the contract suite (spec §17.2: normal/denied/timeout/cancel/retry/mismatch/
// cleanup, plus the compatibility preflight).
const (
	CasePreflight = "preflight"
	CaseNormal    = "normal"
	CaseDenied    = "denied"
	CaseMismatch  = "mismatch"
	CaseTimeout   = "timeout"
	CaseCancel    = "cancel"
	CaseRetry     = "retry"
	CaseCleanup   = "cleanup"
)

// SuiteCases lists the cases in execution order.
var SuiteCases = []string{CasePreflight, CaseNormal, CaseDenied, CaseMismatch, CaseTimeout, CaseCancel, CaseRetry, CaseCleanup}

// RunSuite runs the contract suite against an installed plugin through the real sandbox and
// returns the result with its digest. The digest covers the suite version, plugin id, the
// artifact and fixtures digests, the runner and each case's name, verdict and evidence digest
// (not timings), so a deterministic plugin reproduces it. Approval accepts only a digest that
// this function produced and the service stored.
func RunSuite(ctx context.Context, h *Host, m domain.PluginManifest) (domain.PluginConformance, error) {
	res := domain.PluginConformance{PluginID: ID(m), Suite: Suite, ArtifactDigest: m.Digest, StartedAt: time.Now().UTC()}
	if h == nil || h.Runner == nil {
		return res, errf(CodeSandbox, "plugin execution is not configured (set SF_PLUGIN_DIR)")
	}
	res.Runner = h.Runner.Name()
	if _, err := h.LoadArtifact(m); err != nil {
		return res, err
	}
	rawFx, err := h.Fixtures(m)
	if err != nil {
		return res, errf(CodeArtifact, "conformance.json: %v", err)
	}
	res.FixturesDigest = Digest(rawFx)
	var fx Fixtures
	if err := decodeStrict(rawFx, &fx); err != nil || len(fx.Cases) == 0 {
		return res, errf(CodeArtifact, "conformance.json must hold at least one golden case (cases[].name/input/expect)")
	}
	// Every run of the suite is observed so the cleanup case can prove nothing is left.
	var mu sync.Mutex
	var runs []ExecInfo
	sh := *h
	sh.Observe = func(i ExecInfo) {
		mu.Lock()
		runs = append(runs, i)
		mu.Unlock()
		if h.Observe != nil {
			h.Observe(i)
		}
	}
	add := func(name string, passed bool, evidence any, format string, a ...any) {
		c := domain.PluginConformanceCase{Name: name, Passed: passed, Detail: fmt.Sprintf(format, a...)}
		if evidence != nil {
			b, _ := json.Marshal(evidence)
			c.EvidenceDigest = Digest(b)
		}
		res.Cases = append(res.Cases, c)
	}
	lim := EffectiveLimits(m)
	main := MainOp[m.Contract]

	// preflight: the plugin identifies as this manifest and supports its contract.
	var d DescribeOutput
	if err := callTyped(ctx, &sh, m, m.Contract, OpDescribe, json.RawMessage(`{}`), &d); err != nil {
		add(CasePreflight, false, nil, "describe failed: %v", err)
	} else {
		ok := d.Name == m.Name && d.Version == m.Version && d.Protocol == Protocol && slices.Contains(d.Contracts, m.Contract) &&
			sameSet(d.EntityTypes, m.EntityTypes) && sameSet(d.Actions, m.Actions)
		add(CasePreflight, ok, d, "describe: name=%s version=%s contracts=%v", d.Name, d.Version, d.Contracts)
	}

	// normal: every golden case returns the expected output, valid against the contract.
	normalOK, normalDetail := true, ""
	var evidence []json.RawMessage
	var firstInput json.RawMessage
	for _, c := range fx.Cases {
		if firstInput == nil {
			firstInput = c.Input
		}
		out, err := callValidated(ctx, &sh, m, c.Input, 1)
		if err != nil {
			normalOK, normalDetail = false, fmt.Sprintf("case %q: %v", c.Name, err)
			break
		}
		if !jsonEqual(out, c.Expect) {
			normalOK, normalDetail = false, fmt.Sprintf("case %q: output differs from the expected output", c.Name)
			break
		}
		evidence = append(evidence, out)
	}
	if normalOK {
		normalDetail = fmt.Sprintf("%d golden case(s) matched", len(fx.Cases))
	}
	add(CaseNormal, normalOK, evidence, "%s", normalDetail)

	// denied: input outside the declared contract and an unknown operation are refused with
	// a typed error, never answered as success.
	deniedIn := deniedInput(m, firstInput)
	r1, _, e1 := sh.CallRaw(ctx, m, Request{Contract: m.Contract, Op: main, Input: deniedIn})
	r2, _, e2 := sh.CallRaw(ctx, m, Request{Contract: m.Contract, Op: "sf-conformance-unknown-op", Input: json.RawMessage(`{}`)})
	deniedOK := e1 == nil && e2 == nil && r1.Error != nil && r2.Error != nil && r2.Error.Code == "UNSUPPORTED" &&
		(r1.Error.Code == "UNSUPPORTED" || r1.Error.Code == "POLICY_DENIED" || r1.Error.Code == "INVALID_INPUT")
	add(CaseDenied, deniedOK, []any{errCode(r1), errCode(r2)}, "undeclared input → %s (%v); unknown op → %s (%v)", errCode(r1), e1, errCode(r2), e2)

	// mismatch: a request for a contract version the plugin does not implement is refused.
	r3, _, e3 := sh.CallRaw(ctx, m, Request{Contract: m.Contract + "-sf-conformance-v999", Op: main, Input: firstInput})
	mismatchOK := e3 == nil && r3.Error != nil && (r3.Error.Code == "CONTRACT_MISMATCH" || r3.Error.Code == "UNSUPPORTED")
	add(CaseMismatch, mismatchOK, errCode(r3), "unknown contract version → %s (%v)", errCode(r3), e3)

	// timeout: the normal request completes within the declared wall-clock budget (the host
	// kills runs at that budget; runner tests prove the kill path with hostile plugins).
	t0 := time.Now()
	_, errT := callValidated(ctx, &sh, m, firstInput, 1)
	elapsed := time.Since(t0)
	add(CaseTimeout, errT == nil && elapsed < time.Duration(lim.TimeoutMs)*time.Millisecond, "within-budget",
		"normal request took %d ms of a %d ms budget (%v)", elapsed.Milliseconds(), lim.TimeoutMs, errT)

	// cancel: a run cancelled in flight ends as cancelled or as a complete valid answer,
	// never partial output, and leaves no live sandbox behind.
	cctx, cancel := context.WithCancel(ctx)
	go func() { time.Sleep(5 * time.Millisecond); cancel() }()
	mu.Lock()
	before := len(runs)
	mu.Unlock()
	_, errC := callValidated(cctx, &sh, m, firstInput, 1)
	cancel()
	pe, _ := AsError(errC)
	cancelOutcome := "completed"
	if errC != nil {
		cancelOutcome = "error"
		if pe != nil {
			cancelOutcome = pe.Code
		}
	}
	cancelClean := true
	mu.Lock()
	for _, r := range runs[before:] {
		if !r.Closed {
			cancelClean = false
		}
	}
	mu.Unlock()
	add(CaseCancel, (errC == nil || cancelOutcome == CodeCancelled) && cancelClean, "cancel-clean", "outcome %s, cleaned up: %v", cancelOutcome, cancelClean)

	// retry: a retried request (attempt 2, same request id) returns the same output: every
	// contract operation is idempotent, so the host may retry after a RETRYABLE refusal.
	a1, errA := callValidated(ctx, &sh, m, firstInput, 1)
	a2, errB := callValidated(ctx, &sh, m, firstInput, 2)
	add(CaseRetry, errA == nil && errB == nil && jsonEqual(a1, a2), a1, "attempt 1 vs 2 identical: %v (%v, %v)", errA == nil && errB == nil && jsonEqual(a1, a2), errA, errB)

	// cleanup: every run of the whole suite tore its sandbox down.
	mu.Lock()
	leftovers := 0
	for _, r := range runs {
		if !r.Closed {
			leftovers++
		}
	}
	n := len(runs)
	mu.Unlock()
	add(CaseCleanup, leftovers == 0 && n > 0, "clean", "%d run(s), %d left a sandbox open", n, leftovers)

	res.Passed = len(res.Cases) == len(SuiteCases)
	for _, c := range res.Cases {
		res.Passed = res.Passed && c.Passed
	}
	res.FinishedAt = time.Now().UTC()
	res.Digest = SuiteDigest(res)
	return res, nil
}

// SuiteDigest is the reproducible digest of a suite result.
func SuiteDigest(r domain.PluginConformance) string {
	type c struct {
		Name     string `json:"name"`
		Passed   bool   `json:"passed"`
		Evidence string `json:"evidence"`
	}
	cs := make([]c, 0, len(r.Cases))
	for _, x := range r.Cases {
		cs = append(cs, c{x.Name, x.Passed, x.EvidenceDigest})
	}
	b, _ := json.Marshal(map[string]any{"suite": r.Suite, "plugin_id": r.PluginID, "artifact_digest": r.ArtifactDigest,
		"fixtures_digest": r.FixturesDigest, "runner": r.Runner, "passed": r.Passed, "cases": cs})
	return Digest(b)
}

func callTyped(ctx context.Context, h *Host, m domain.PluginManifest, contract, op string, input json.RawMessage, out any) error {
	resp, _, err := h.CallRaw(ctx, m, Request{Contract: contract, Op: op, Input: input})
	if err != nil {
		return err
	}
	if resp.Error != nil {
		return &Error{Code: CodeRefused, PluginCode: resp.Error.Code, Message: "plugin refused"}
	}
	return decodeStrict(resp.Output, out)
}

// callValidated runs the main operation and validates the typed output; it returns the
// canonical output JSON.
func callValidated(ctx context.Context, h *Host, m domain.PluginManifest, input json.RawMessage, attempt int) (json.RawMessage, error) {
	resp, _, err := h.CallRaw(ctx, m, Request{Contract: m.Contract, Op: MainOp[m.Contract], Attempt: attempt, RequestID: "preq_conformance", Input: input})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, &Error{Code: CodeRefused, PluginCode: resp.Error.Code, Message: "plugin refused a golden request"}
	}
	switch m.Contract {
	case ContractTransform:
		var in TransformInput
		var out TransformOutput
		if err := decodeStrict(input, &in); err != nil {
			return nil, fmt.Errorf("fixture input is not sf.transform/v1: %v", err)
		}
		if err := decodeStrict(resp.Output, &out); err != nil {
			return nil, errf(CodeContract, "output: %v", err)
		}
		if !slices.Contains(m.EntityTypes, in.EntityType) {
			return nil, fmt.Errorf("fixture entity type %q is not declared by the manifest", in.EntityType)
		}
		if err := ValidateTransformOutput(in, out); err != nil {
			return nil, errf(CodeContract, "%v", err)
		}
		return canonical(resp.Output), nil
	case ContractLabAction:
		var in LabActionInput
		var out LabActionOutput
		if err := decodeStrict(input, &in); err != nil {
			return nil, fmt.Errorf("fixture input is not sf.lab-action/v1: %v", err)
		}
		if err := decodeStrict(resp.Output, &out); err != nil {
			return nil, errf(CodeContract, "output: %v", err)
		}
		if !slices.Contains(m.Actions, in.Adapter) {
			return nil, fmt.Errorf("fixture action %q is not declared by the manifest", in.Adapter)
		}
		if err := ValidateLabActionOutput(in, out); err != nil {
			return nil, errf(CodeContract, "%v", err)
		}
		return canonical(resp.Output), nil
	}
	return nil, errf(CodeContract, "unsupported contract %q", m.Contract)
}

// deniedInput rewrites a golden input to target something the manifest does not declare.
func deniedInput(m domain.PluginManifest, golden json.RawMessage) json.RawMessage {
	var obj map[string]any
	if json.Unmarshal(golden, &obj) != nil || obj == nil {
		obj = map[string]any{}
	}
	switch m.Contract {
	case ContractTransform:
		obj["entity_type"] = "sf_conformance_undeclared"
	case ContractLabAction:
		obj["adapter"] = "sf-conformance.undeclared@1"
	}
	b, _ := json.Marshal(obj)
	return b
}

func errCode(r Response) string {
	if r.Error == nil {
		return "none"
	}
	return r.Error.Code
}

func sameSet(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	sort.Strings(x)
	sort.Strings(y)
	return slices.Equal(x, y)
}

func canonical(b []byte) json.RawMessage {
	var v any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return b
	}
	out, err := json.Marshal(v)
	if err != nil {
		return b
	}
	return out
}

func jsonEqual(a, b json.RawMessage) bool {
	return bytes.Equal(canonical(a), canonical(b))
}
