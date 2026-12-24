package service

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

const BundleVersion = "1"

// keys loads or creates the ed25519 bundle signing key (kept under DataDir/keys, mode 0600).
// Only a successful load is memoized: a transient failure (engine unavailable, the first
// caller's request cancelled) is retried on the next call instead of being cached.
func (s *Service) keys(ctx context.Context) (string, string, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.keyLoaded {
		return s.signingKey, s.publicKey, nil
	}
	ctx = context.WithoutCancel(ctx) // key creation must not depend on one request's lifetime
	sk, pk, err := s.loadKeys(ctx)
	if err != nil {
		return "", "", err
	}
	s.signingKey, s.publicKey, s.keyLoaded = sk, pk, true
	return sk, pk, nil
}

func (s *Service) loadKeys(ctx context.Context) (string, string, error) {
	if s.Cfg.SigningKey != "" {
		// A configured key (SF_BUNDLE_SIGNING_KEY, shared by every pod) is a base64 Ed25519
		// seed. Its public key is derived here; a supplied SF_BUNDLE_PUBLIC_KEY must match it,
		// or bundles would be signed by a key that replay does not trust.
		seed, err := base64.StdEncoding.DecodeString(s.Cfg.SigningKey)
		if err != nil || len(seed) != ed25519.SeedSize {
			return "", "", errors.New("SF_BUNDLE_SIGNING_KEY must be a base64 32-byte Ed25519 seed; generate a pair with `stateforensics keygen`")
		}
		derived := base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey))
		if pk := os.Getenv("SF_BUNDLE_PUBLIC_KEY"); pk != "" && pk != derived {
			return "", "", errors.New("SF_BUNDLE_PUBLIC_KEY does not match SF_BUNDLE_SIGNING_KEY; use the pair printed by `stateforensics keygen`")
		}
		var k struct {
			PublicKey string `json:"public_key"`
		}
		if err := s.Engine.Call(ctx, "keygen", nil, &k); err != nil { // validate engine availability
			return "", "", err
		}
		return s.Cfg.SigningKey, derived, nil
	}
	p := filepath.Join(s.Cfg.DataDir, "keys", "bundle-signing.json")
	var k struct {
		SigningKey string `json:"signing_key"`
		PublicKey  string `json:"public_key"`
	}
	read := func() (bool, error) {
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err := json.Unmarshal(b, &k); err != nil || k.SigningKey == "" || k.PublicKey == "" {
			return false, fmt.Errorf("bundle signing key file %s is unreadable or incomplete", p)
		}
		return true, nil
	}
	if ok, err := read(); ok || err != nil {
		return k.SigningKey, k.PublicKey, err
	}
	if err := s.Engine.Call(ctx, "keygen", nil, &k); err != nil {
		return "", "", err
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	// Pods sharing /data may start together: publish the key with an exclusive link of a
	// complete temporary file, so exactly one generated key wins and every pod reads it.
	b, _ := json.Marshal(k)
	tmp, err := os.CreateTemp(filepath.Dir(p), ".bundle-signing-*.tmp")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return "", "", err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return "", "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", "", err
	}
	if err := tmp.Close(); err != nil {
		return "", "", err
	}
	if err := os.Link(tmp.Name(), p); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", "", fmt.Errorf("publish bundle signing key: %w", err)
	}
	k.SigningKey, k.PublicKey = "", ""
	if ok, err := read(); !ok || err != nil {
		if err == nil {
			err = errors.New("bundle signing key was not persisted")
		}
		return "", "", err
	}
	return k.SigningKey, k.PublicKey, nil
}

// PublicKey returns the bundle verification key (base64 ed25519).
func (s *Service) PublicKey(ctx context.Context) (string, error) {
	_, pk, err := s.keys(ctx)
	return pk, err
}

func jsonl(items []json.RawMessage) string {
	var b strings.Builder
	for _, it := range items {
		b.Write(it)
		b.WriteByte('\n')
	}
	return b.String()
}

// stripRaw removes raw source keys from exported events (tokenized refs stay).
func stripRaw(evs []json.RawMessage) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(evs))
	for _, e := range evs {
		var m map[string]json.RawMessage
		if json.Unmarshal(e, &m) != nil {
			continue
		}
		delete(m, "source_key")
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out
}

type ExportRequest struct {
	FindingID string `json:"finding_id,omitempty"`
	PlanID    string `json:"plan_id,omitempty"`
}

// ExportBundle builds a signed Forensic Case Bundle (§8.6) with sanitized evidence only.
func (s *Service) ExportBundle(ctx context.Context, project string, req ExportRequest) (domain.Bundle, error) {
	p, err := s.authorize(ctx, project, auth.BundleExport)
	if err != nil {
		return domain.Bundle{}, err
	}
	if pol, err := s.policy(ctx, project); err != nil {
		return domain.Bundle{}, err
	} else if !pol.ExportAllowed {
		return domain.Bundle{}, Denied("the project policy (version %d) does not allow case-bundle exports", pol.Version)
	}
	var plan *domain.RecoveryPlan
	findingID := req.FindingID
	if req.PlanID != "" {
		var pl domain.RecoveryPlan
		if err := s.Store.Get(ctx, storage.KPlan, project, req.PlanID, &pl); err != nil {
			return domain.Bundle{}, err
		}
		plan, findingID = &pl, pl.FindingIDs[0]
	}
	if findingID == "" {
		return domain.Bundle{}, Invalid("finding_id or plan_id required")
	}
	c, err := s.loadCase(ctx, project, findingID, "")
	if err != nil {
		return domain.Bundle{}, err
	}
	// Export always needs a valid, non-rejected export-scope approval (docs/guides/bundles.md):
	// for a plan, on that plan; for a finding, on a recovery plan of that finding or a
	// finding-scoped export approval by a reviewer other than the exporter. Every finding
	// category that describes a case can be exported; MATCHED (nothing to investigate) and
	// INFRA_ERROR (the evaluation failed, so there is no evidence of the data) cannot.
	if plan != nil {
		if err := s.exportApproved(ctx, project, *plan); err != nil {
			return domain.Bundle{}, err
		}
	} else {
		if !exportableCategory(c.Finding.Category) {
			return domain.Bundle{}, errf(CodeUnsupported, 400, "a %s finding is not a case and cannot be exported; exportable categories: %s", c.Finding.Category, strings.Join(exportableCategories, ", "))
		}
		if err := s.findingExportApproved(ctx, project, findingID); err != nil {
			if ferr := s.findingScopedExportApproved(ctx, project, c.Finding, p.Subject); ferr != nil {
				return domain.Bundle{}, ferr
			}
		}
	}
	experiments := s.experimentsFor(ctx, project, findingID)
	// Fields classified pii/secret are tokenized one-way in the exported events and views;
	// derived files that would still reveal them make the export fail closed.
	restricted, err := s.restrictedFields(ctx, project, c)
	if err != nil {
		return domain.Bundle{}, err
	}
	ids, err := s.identifierFields(ctx, project, c)
	if err != nil {
		return domain.Bundle{}, err
	}
	// A pii/secret field that is also an identifier would leave as a reversible identifier
	// token: refuse instead of weakening the one-way rule for restricted fields.
	for src, set := range restricted {
		for f := range set {
			if ids[src][f] {
				return domain.Bundle{}, Denied("field %s of source %s is classified pii/secret and is an identifier (entity key or id field); identifiers leave only as reversible tokens, so export is refused", f, src)
			}
		}
	}
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		return domain.Bundle{}, err
	}
	tok := &tokenizer{salt: salt, restricted: restricted, clear: map[string]bool{}}
	idt, err := newIDTokenizer(salt, ids)
	if err != nil {
		return domain.Bundle{}, err
	}
	san, err := s.sanitizedCase(ctx, c, tok, idt, experiments)
	if err != nil {
		return domain.Bundle{}, err
	}
	replay := map[string]any{"rules": c.Doc.engineRules(), "cutoff": c.Rec.Cutoff, "completeness": c.Completeness, "parents": san.parents, "gaps": c.Gaps,
		"logical_id": san.finding.LogicalID, "rule_id": san.finding.RuleID, "signature": san.finding.Signature}
	for k, v := range san.caseInputs {
		replay[k] = v
	}
	// Evidence-graph inputs besides events/gaps/parents, so replay rebuilds the same graph.
	for _, k := range []string{"identity", "crosswalk_revision", "input_truncated"} {
		if v, ok := san.graphIn[k]; ok {
			replay[k] = v
		}
	}
	events, views := san.events, san.views
	files := []map[string]string{
		{"path": "finding.json", "content": string(san.findingRaw), "classification": "sanitized"},
		{"path": "events.jsonl", "content": jsonl(events), "classification": "sanitized"},
		{"path": "views.jsonl", "content": jsonl(views), "classification": "sanitized"},
		{"path": "graph.json", "content": string(san.graph), "classification": "sanitized"},
		{"path": "timeline.json", "content": string(san.timeline), "classification": "sanitized"},
		{"path": "hypotheses.json", "content": string(san.hypotheses), "classification": "sanitized"},
		{"path": "impact.json", "content": string(san.impact), "classification": "sanitized"},
		{"path": "divergence.json", "content": nullJSON(san.divergence), "classification": "sanitized"},
		{"path": "replay.json", "content": mustJSON(replay), "classification": "sanitized"},
		{"path": "coverage.json", "content": mustJSON(map[string]any{"completeness": c.Completeness, "summary": c.Rec.Summary, "reconciliation": c.Rec.ID, "rule_hash": c.Rec.RuleHash, "crosswalk_revision": c.Rec.CrosswalkRevision}), "classification": "sanitized"},
	}
	scope := map[string]any{"project": project, "finding": findingID, "logical_id": san.finding.LogicalID, "category": c.Finding.Category, "sources": c.Rec.Sources}
	if plan != nil {
		trials, _ := s.ListTrials(ctx, project, plan.ID)
		var vers []domain.VerificationResult
		_ = listAll(ctx, s.Store, storage.KVerification, project, map[string]any{"plan_id": plan.ID}, &vers)
		files = append(files,
			map[string]string{"path": "plan.json", "content": idt.text(mustJSON(plan)), "classification": "sanitized"},
			map[string]string{"path": "trials.json", "content": idt.text(mustJSON(trials)), "classification": "sanitized"},
			map[string]string{"path": "verifications.json", "content": idt.text(mustJSON(vers)), "classification": "sanitized"},
			map[string]string{"path": "LIMITATIONS.md", "content": "# Limitations\n\n" + liveWarning + "\n\nVerdict: " + plan.Verdict + "\n", "classification": "sanitized"})
		scope["plan"] = plan.ID
	}
	var ver struct {
		Version string `json:"version"`
	}
	_ = s.Engine.Call(ctx, "version", nil, &ver)
	caseID := "case-" + hashJSON(scope)[7:23]
	manifest := map[string]any{"bundle_version": BundleVersion, "case_id": caseID, "created_at": s.Now().Format(time.RFC3339), "scope": scope, "source_completeness": c.Completeness,
		"versions": map[string]any{"engine": ver.Version, "rules_hash": c.Rec.RuleHash, "bundle_format": BundleVersion}, "files": []any{}, "inputs_digest": hashJSON(events),
		"replay": map[string]any{"mode": "offline", "requires": "sf-engine (no network, no model)", "tables": bundleTables},
		"policy": map[string]any{"classification": "sanitized", "raw_keys": "excluded", "restricted_fields": "tokenized", "identifiers": "tokenized (project-keyed, reversible only with the project key)",
			"derived_files": "re-derived from the tokenized evidence", "ai_proposals": "excluded", "production_writes": "none"},
		"signature": nil}
	// Fail closed: a clear restricted value anywhere in the bundle (also inside identifiers
	// such as logical ids, graph node ids, replay.json or the manifest scope, which happens
	// when a pii/secret field is part of the entity key) refuses the export.
	all := append(slices.Clone(files), map[string]string{"path": "manifest.json", "content": mustJSON(manifest)})
	masked := make([]map[string]string, len(all))
	for i, f := range all {
		masked[i] = map[string]string{"path": f["path"], "content": maskedTokens.ReplaceAllString(f["content"], " ")}
	}
	if leak := tok.leak(masked); leak != "" {
		return domain.Bundle{}, Denied("a field classified pii/secret appears in derived evidence (%s), e.g. because the finding is about it; export refused", leak)
	}
	// Fail closed as well when a clear identifier is still present anywhere.
	if leak := idt.leak(all, tok); leak != "" {
		return domain.Bundle{}, Denied("a clear identifier remains in %s after tokenization; export refused", leak)
	}
	sk, pk, err := s.keys(ctx)
	if err != nil {
		return domain.Bundle{}, err
	}
	var z struct {
		ZipB64 string `json:"zip_b64"`
	}
	if err := s.Engine.Call(ctx, "bundle_create", map[string]any{"manifest": manifest, "files": files, "signing_key": sk, "tables": []string{"events.jsonl", "views.jsonl"}}, &z); err != nil {
		return domain.Bundle{}, err
	}
	zb, err := base64.StdEncoding.DecodeString(z.ZipB64)
	if err != nil {
		return domain.Bundle{}, err
	}
	art, err := s.putArtifact(ctx, project, "bundle.zip", "bundles", zb, s.Cfg.BundleTTL)
	if err != nil {
		return domain.Bundle{}, err
	}
	b := domain.Bundle{ID: domain.NewID("bdl"), ProjectID: project, CaseID: caseID, ArtifactRef: art.Digest, Bytes: len(zb), Signer: pk, ReplayMode: "offline", CreatedBy: p.Subject,
		CreatedAt: s.Now(), ExpiresAt: s.Now().Add(s.Cfg.BundleTTL)}
	if plan != nil {
		b.PlanID = plan.ID
	}
	if err := s.Store.Create(ctx, storage.KBundle, project, b.ID, b); err != nil {
		return b, err
	}
	s.audit(ctx, project, "bundle.export", b.ID, map[string]any{"case": caseID, "digest": art.Digest, "bytes": len(zb)})
	return b, nil
}

// bundleTables are the JSONL members that also get a Parquet copy (member -> source table).
var bundleTables = map[string]string{"events.parquet": "events.jsonl", "views.parquet": "views.jsonl"}

// exportableCategories are the finding categories that describe a case and can be exported.
var exportableCategories = []string{"CONFIRMED_MISMATCH", "POSSIBLE_MISMATCH", "AMBIGUOUS_IDENTITY", "SOURCE_GAP", "PENDING_WINDOW", "EXPECTED_DIFFERENCE", "UNKNOWN_RULE"}

func exportableCategory(c string) bool { return slices.Contains(exportableCategories, c) }

// sanitizedCase is the evidence of a case as it leaves in a bundle: restricted fields
// tokenized one-way, identifiers tokenized with the project key, and the finding, graph,
// timeline, hypotheses and impact re-derived by the engine from that tokenized evidence, so
// the bundle is self-consistent and replays to the same signature and graph digest.
type sanitizedCase struct {
	events, views                       []json.RawMessage
	parents                             map[string]string
	caseInputs                          map[string]json.RawMessage
	finding                             finding
	findingRaw                          json.RawMessage
	graph, timeline, hypotheses, impact json.RawMessage
	divergence                          json.RawMessage
	// graphIn is the evidence-graph request over the tokenized case (identity provenance
	// included), so replay rebuilds the same graph from the bundle alone.
	graphIn map[string]any
}

func (s *Service) sanitizedCase(ctx context.Context, c *caseContext, tok *tokenizer, idt *idTokenizer, experiments []map[string]any) (*sanitizedCase, error) {
	sc := &sanitizedCase{}
	sc.events = idt.events(tok.events(stripRaw(c.Events)))
	sc.views = idt.views(tok.views(c.Views))
	sc.parents = idt.parents(c.Parents)
	sc.caseInputs = idt.caseInputs(c.CaseInputs)
	wantLID := idt.logicalID(c.Finding.LogicalID)
	var rec struct {
		Findings []json.RawMessage `json:"findings"`
	}
	if err := s.Engine.Call(ctx, "reconcile", reconcileRequest(c.Doc.engineRules(), c.Rec.Cutoff, sc.views, c.Completeness, sc.caseInputs), &rec); err != nil {
		return nil, err
	}
	for _, raw := range rec.Findings {
		var f finding
		if json.Unmarshal(raw, &f) == nil && f.LogicalID == wantLID && f.RuleID == c.Finding.RuleID {
			sc.finding, sc.findingRaw = f, raw
		}
	}
	// Tokenization keeps equality, so the outcome stays the same unless a rule reads the text
	// of an identifier (a prefix, a pattern, a number): then the bundle could not show this
	// finding faithfully, and the export is refused.
	if sc.findingRaw == nil || sc.finding.Category != c.Finding.Category {
		got := "no finding"
		if sc.findingRaw != nil {
			got = sc.finding.Category
		}
		return nil, Denied("with identifiers tokenized the case evaluates to %s instead of %s (a rule depends on the text of an identifier); export refused", got, c.Finding.Category)
	}
	graphIn := c.graphInput()
	graphIn["events"], graphIn["findings"], graphIn["parents"], graphIn["focus"] = sc.events, []json.RawMessage{sc.findingRaw}, sc.parents, []string{wantLID}
	if len(c.Identity) > 0 {
		graphIn["identity"] = idt.identity(c.Identity)
	}
	sc.graphIn = graphIn
	var g struct {
		Graph    json.RawMessage `json:"graph"`
		Timeline json.RawMessage `json:"timeline"`
	}
	if err := s.Engine.Call(ctx, "graph", graphIn, &g); err != nil {
		return nil, err
	}
	sibs := []json.RawMessage{}
	for _, raw := range c.Siblings {
		if b, ok := idt.sibling(raw); ok {
			sibs = append(sibs, b)
		}
	}
	var ex struct {
		Hypotheses json.RawMessage `json:"hypotheses"`
		Impact     json.RawMessage `json:"impact"`
		Divergence json.RawMessage `json:"divergence"`
	}
	if err := s.Engine.Call(ctx, "explain", map[string]any{"finding": sc.findingRaw, "graph": graphIn, "all_findings": sibs, "incomplete_sources": nonNilStr(c.Incomplete),
		"experiments": experiments, "ai_proposals": []json.RawMessage{}}, &ex); err != nil {
		return nil, err
	}
	sc.graph, sc.timeline, sc.hypotheses, sc.impact, sc.divergence = g.Graph, g.Timeline, ex.Hypotheses, ex.Impact, ex.Divergence
	return sc, nil
}

// ApproveFindingExport records a reviewer's export decision on a finding, bound to the
// finding's signature (a new revision needs a new approval). Recovery plans exist only for
// CONFIRMED_MISMATCH, so this is how the other exportable categories get export authority.
// The reviewer cannot export on their own approval (unless local self-approval mode).
func (s *Service) ApproveFindingExport(ctx context.Context, project, findingID string, req ApprovalRequest) (domain.Approval, error) {
	p, err := s.authorize(ctx, project, auth.PlanApprove)
	if err != nil {
		return domain.Approval{}, err
	}
	if req.Decision != "approve" && req.Decision != "reject" {
		return domain.Approval{}, Invalid("decision must be approve or reject")
	}
	if req.Scope == "" {
		req.Scope = "export"
	}
	if req.Scope != "export" {
		return domain.Approval{}, Invalid("a finding approval has scope export (lab rehearsal is approved on a recovery plan)")
	}
	var f domain.FindingRecord
	if err := s.Store.Get(ctx, storage.KFinding, project, findingID, &f); err != nil {
		return domain.Approval{}, err
	}
	if !exportableCategory(f.Category) {
		return domain.Approval{}, errf(CodeUnsupported, 400, "a %s finding is not a case and cannot be exported", f.Category)
	}
	pol, err := s.policy(ctx, project)
	if err != nil {
		return domain.Approval{}, err
	}
	inputHash := findingExportHash(f)
	id := "apr-" + hashJSON([]string{findingID, p.Subject, req.Scope, inputHash})[7:27]
	var existing domain.Approval
	if s.Store.Get(ctx, storage.KApproval, project, id, &existing) == nil && existing.Decision == req.Decision && existing.PolicyHash == pol.Hash {
		return existing, nil // idempotent
	}
	a := domain.Approval{ID: id, ProjectID: project, SubjectKind: "finding", SubjectID: findingID, InputHash: inputHash, Reviewer: p.Subject, Decision: req.Decision, Scope: req.Scope,
		Comment: req.Comment, ExpiresAt: s.Now().Add(s.Cfg.ApprovalTTL), CreatedAt: s.Now(), PolicyVersion: pol.Version, PolicyHash: pol.Hash}
	if err := s.Store.Put(ctx, storage.KApproval, project, a.ID, a); err != nil {
		return a, err
	}
	s.audit(ctx, project, "finding.approval", findingID, map[string]any{"decision": req.Decision, "scope": req.Scope, "input_hash": inputHash,
		"policy_version": pol.Version, "policy_hash": pol.Hash})
	return a, nil
}

func findingExportHash(f domain.FindingRecord) string {
	return hashJSON([]any{f.ID, f.Revision, f.Signature, f.Category})
}

// findingScopedExportApproved allows a finding export on an unexpired finding-scoped export
// approval for the finding's current signature, given by someone other than the exporter;
// any matching rejection blocks.
func (s *Service) findingScopedExportApproved(ctx context.Context, project string, f domain.FindingRecord, exporter string) error {
	var apps []domain.Approval
	_ = listAll(ctx, s.Store, storage.KApproval, project, map[string]any{"subject_id": f.ID}, &apps)
	hash := findingExportHash(f)
	selfOK, pol, err := s.selfApproval(ctx, project)
	if err != nil {
		return err
	}
	ok, self := false, false
	for _, a := range apps {
		if a.SubjectKind != "finding" || a.Scope != "export" || a.InputHash != hash || s.Now().After(a.ExpiresAt) {
			continue
		}
		if a.Decision == "reject" {
			return &Error{Code: CodeApprovalRequired, Status: 403, Message: "a reviewer rejected the export of this finding"}
		}
		// An approval made under an earlier project policy is stale (as for plan approvals).
		if a.PolicyHash != pol.Hash && (a.PolicyHash != "" || pol.Version != 0) {
			continue
		}
		if a.Reviewer == exporter && !selfOK {
			self = true
			continue
		}
		ok = true
	}
	if ok {
		return nil
	}
	if self {
		return &Error{Code: CodeApprovalRequired, Status: 403, Message: "the export approval was given by the exporter; another reviewer must approve or export"}
	}
	return &Error{Code: CodeApprovalRequired, Status: 403, Message: "export requires a valid reviewer approval with scope export on this finding (POST .../findings/{id}/approvals) or on one of its recovery plans"}
}

// exportApproved requires an unexpired, unrejected plan with a valid export-scope approval.
// A lab_rehearsal approval is not export authority.
func (s *Service) exportApproved(ctx context.Context, project string, plan domain.RecoveryPlan) error {
	if s.Now().After(plan.ExpiresAt) {
		return Conflict("plan expired; create a new plan")
	}
	if plan.State == "REJECTED" {
		return &Error{Code: CodeApprovalRequired, Status: 403, Message: "the plan was rejected by a reviewer; it cannot be exported"}
	}
	if !s.validApproval(ctx, project, plan, "export") {
		return &Error{Code: CodeApprovalRequired, Status: 403, Message: "export requires a valid reviewer approval with scope export"}
	}
	return nil
}

// findingExportApproved allows a finding export only when a recovery plan of that finding
// holds a valid export approval (approvals are recorded on plans).
func (s *Service) findingExportApproved(ctx context.Context, project, findingID string) error {
	var plans []domain.RecoveryPlan
	if err := listAll(ctx, s.Store, storage.KPlan, project, nil, &plans); err != nil {
		return err
	}
	for _, p := range plans {
		for _, f := range p.FindingIDs {
			if f == findingID && s.exportApproved(ctx, project, p) == nil {
				return nil
			}
		}
	}
	return &Error{Code: CodeApprovalRequired, Status: 403, Message: "export requires a valid reviewer approval with scope export on a recovery plan of this finding"}
}

// restrictedFields maps each source of the case to the field names classified pii/secret in
// its spec, including the logical names the rule set maps onto them.
func (s *Service) restrictedFields(ctx context.Context, project string, c *caseContext) (map[string]map[string]bool, error) {
	var ets map[string]struct {
		Sources map[string]struct {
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
		for f, class := range src.Spec.FieldClassifications {
			if sources.RestrictedClasses[class] {
				set[f] = true
			}
		}
		if len(set) == 0 {
			continue
		}
		for _, et := range ets {
			for logical, sf := range et.Sources[src.Spec.SourceID].FieldMap {
				if set[sf] {
					set[logical] = true
				}
			}
		}
		out[src.Spec.SourceID] = set
	}
	return out, nil
}

// tokenizer replaces restricted field values with salted digests and remembers the clear
// values so derived files can be checked for leaks.
type tokenizer struct {
	salt       string
	restricted map[string]map[string]bool
	clear      map[string]bool
	// structural are ledger positions and identifiers generated from them (partitions,
	// "<partition>/<offset>" deliveries, generated event ids such as snap:<read>:<n>), seen in
	// the exported events. Short restricted values are not matched inside them (leak).
	structural map[string]bool
}

// noteStructural records the ledger positions of one exported event and its event id when
// the connector generated it from those positions. A declared event id is data and is kept
// in the leak check.
func (t *tokenizer) noteStructural(partition, offset, eventID string) {
	if t.structural == nil {
		t.structural = map[string]bool{}
	}
	if partition == "" {
		return
	}
	t.structural[partition] = true
	if offset == "" {
		return
	}
	t.structural[partition+"/"+offset] = true
	read, isSnap := strings.CutPrefix(partition, "snapshot:")
	switch {
	case eventID == partition+":"+offset, eventID == partition+":row:"+offset,
		isSnap && eventID == "snap:"+read+":"+offset:
		t.structural[eventID] = true
	}
}

func (t *tokenizer) fields(source string, fields map[string]json.RawMessage) {
	for name, raw := range fields {
		if !t.restricted[source][name] {
			continue
		}
		var v struct {
			T string          `json:"t"`
			V json.RawMessage `json:"v"`
		}
		if json.Unmarshal(raw, &v) != nil || len(v.V) == 0 || v.T == "absent" || v.T == "null" {
			continue
		}
		t.clear[string(v.V)] = true
		h := sha256.Sum256([]byte(t.salt + "\x1f" + source + "\x1f" + name + "\x1f" + string(v.V)))
		fields[name], _ = json.Marshal(map[string]string{"t": "str", "v": "tok:" + hex.EncodeToString(h[:12])})
	}
}

func (t *tokenizer) events(evs []json.RawMessage) []json.RawMessage {
	if len(t.restricted) == 0 {
		return evs
	}
	out := make([]json.RawMessage, 0, len(evs))
	for _, e := range evs {
		var m map[string]json.RawMessage
		var head struct {
			Source    string                     `json:"source"`
			Partition string                     `json:"partition"`
			Offset    *string                    `json:"offset"`
			EventID   string                     `json:"event_id"`
			Fields    map[string]json.RawMessage `json:"fields"`
		}
		if json.Unmarshal(e, &m) != nil || json.Unmarshal(e, &head) != nil {
			continue
		}
		off := ""
		if head.Offset != nil {
			off = *head.Offset
		}
		t.noteStructural(head.Partition, off, head.EventID)
		if head.Fields != nil {
			t.fields(head.Source, head.Fields)
			m["fields"], _ = json.Marshal(head.Fields)
		}
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out
}

func (t *tokenizer) views(vs []json.RawMessage) []json.RawMessage {
	if len(t.restricted) == 0 {
		return vs
	}
	out := make([]json.RawMessage, 0, len(vs))
	for _, v := range vs {
		var m map[string]json.RawMessage
		var srcs map[string]map[string]json.RawMessage
		if json.Unmarshal(v, &m) != nil {
			continue
		}
		if json.Unmarshal(m["sources"], &srcs) == nil {
			for name, st := range srcs {
				var fields map[string]json.RawMessage
				if json.Unmarshal(st["fields"], &fields) == nil && fields != nil {
					t.fields(name, fields)
					st["fields"], _ = json.Marshal(fields)
				}
				var hist []map[string]json.RawMessage
				if json.Unmarshal(st["history"], &hist) == nil && hist != nil {
					for _, h := range hist {
						t.fields(name, h)
					}
					st["history"], _ = json.Marshal(hist)
				}
			}
			m["sources"], _ = json.Marshal(srcs)
		}
		b, _ := json.Marshal(m)
		out = append(out, b)
	}
	return out
}

// leak names the first file that still contains a clear restricted value: as JSON, or bare
// (a string's decoded text, or its JSON-escaped text) embedded in a longer string such as a
// logical id "order_line:<value>:1" or a graph node id. Values of four or more characters
// match as any substring of the file. Shorter values and numbers match as a token delimited
// by non-alphanumeric characters, and not inside ledger positions and identifiers generated
// from them (structuralFree): offsets, partitions, sequence numbers, revisions, digests,
// timestamps and generated event ids carry no field data, and a short value such as "7"
// would otherwise match an offset and refuse every export. The
// check stays fail-closed for field values and identifiers derived from data.
func (t *tokenizer) leak(files []map[string]string) string {
	type needle struct {
		s     string
		token bool
	}
	var needles []needle
	for raw := range t.clear {
		var str string
		var num json.Number
		switch {
		case json.Unmarshal([]byte(raw), &str) == nil:
			// The quoted JSON form contains the decoded text, so the text forms cover it.
			esc, _ := json.Marshal(str)
			for _, form := range []string{str, string(esc[1 : len(esc)-1])} {
				if form != "" {
					needles = append(needles, needle{s: form, token: utf8.RuneCountInString(form) < 4})
				}
			}
		case json.Unmarshal([]byte(raw), &num) == nil, raw == "true", raw == "false":
			needles = append(needles, needle{s: raw, token: true})
		default:
			needles = append(needles, needle{s: raw})
		}
	}
	for _, f := range files {
		content, free := f["content"], ""
		for _, n := range needles {
			if !n.token {
				if strings.Contains(content, n.s) {
					return f["path"]
				}
				continue
			}
			if free == "" {
				free = t.structuralFree(content)
			}
			if containsToken(free, n.s) {
				return f["path"]
			}
		}
	}
	return ""
}

// structuralKeys are JSON keys whose values are ledger positions or derived metadata, never
// field data.
var structuralKeys = map[string]bool{"offset": true, "partition": true, "seq": true, "revision": true, "batch_revision": true, "digest": true}

// timestampRe matches RFC 3339 timestamps.
var timestampRe = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})?`)

// structuralFree returns content without structural values: the values of structuralKeys in
// JSON or JSONL content, the recorded ledger positions and generated event ids wherever they
// occur (also inside graph node ids and labels), and RFC 3339 timestamps. Each removal leaves
// a space, so neighbouring text stays delimited.
func (t *tokenizer) structuralFree(content string) string {
	out := content
	if v, ok := decodeJSON(content); ok {
		out = encodeJSON(stripKeys(v))
	} else if lines := strings.Split(content, "\n"); len(lines) > 1 {
		parts := make([]string, 0, len(lines))
		ok := true
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				continue
			}
			v, good := decodeJSON(l)
			if !good {
				ok = false
				break
			}
			parts = append(parts, encodeJSON(stripKeys(v)))
		}
		if ok {
			out = strings.Join(parts, "\n")
		}
	}
	ids := make([]string, 0, len(t.structural))
	for id := range t.structural {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return len(ids[i]) > len(ids[j]) })
	for _, id := range ids {
		out = strings.ReplaceAll(out, id, " ")
	}
	return timestampRe.ReplaceAllString(out, " ")
}

func decodeJSON(s string) (any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return nil, false
	}
	return v, true
}

func encodeJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}

func stripKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if structuralKeys[k] {
				delete(x, k)
				continue
			}
			x[k] = stripKeys(val)
		}
	case []any:
		for i := range x {
			x[i] = stripKeys(x[i])
		}
	}
	return v
}

// containsToken reports whether v occurs in s delimited by non-alphanumeric characters.
func containsToken(s, v string) bool {
	isAlnum := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	for i := 0; ; {
		j := strings.Index(s[i:], v)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(v)
		before, _ := utf8.DecodeLastRuneInString(s[:start])
		after, _ := utf8.DecodeRuneInString(s[end:])
		if (start == 0 || !isAlnum(before)) && (end == len(s) || !isAlnum(after)) {
			return true
		}
		i = start + 1
	}
}

// nullJSON is the JSON text of an optional raw value ("null" when absent).
func nullJSON(v json.RawMessage) string {
	if len(v) == 0 {
		return "null"
	}
	return string(v)
}

func mustJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

func (s *Service) GetBundle(ctx context.Context, project, id string) (domain.Bundle, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return domain.Bundle{}, err
	}
	var b domain.Bundle
	return b, s.Store.Get(ctx, storage.KBundle, project, id, &b)
}

func (s *Service) DownloadBundle(ctx context.Context, project, id string) ([]byte, domain.Bundle, error) {
	if _, err := s.authorize(ctx, project, auth.BundleExport); err != nil {
		return nil, domain.Bundle{}, err
	}
	var b domain.Bundle
	if err := s.Store.Get(ctx, storage.KBundle, project, id, &b); err != nil {
		return nil, b, err
	}
	if s.Now().After(b.ExpiresAt) {
		return nil, b, NotFound()
	}
	z, err := s.CAS.Get(ctx, "bundles", b.ArtifactRef)
	if errors.Is(err, cas.ErrNotFound) {
		return nil, b, NotFound() // bundle artifact expired with its retention class
	}
	s.audit(ctx, project, "bundle.download", id, nil)
	return z, b, err
}

type ReplayResult struct {
	Valid   bool   `json:"valid"`
	Signer  string `json:"signer"`
	Trusted bool   `json:"trusted"`
	// SignerMatchesSuppliedKey reports that the signer equals a key supplied with the
	// request. Such a key is the caller's claim, not a key this deployment trusts.
	SignerMatchesSuppliedKey bool   `json:"signer_matches_supplied_key,omitempty"`
	CaseID                   string `json:"case_id"`
	FindingReproduced        bool   `json:"finding_reproduced"`
	ReproducedCategory       string `json:"reproduced_category"`
	GraphDigestMatch         bool   `json:"graph_digest_match"`
	// TablesRead are the Parquet members the replay read its events and views from;
	// TableDigestMatch reports that they read back to exactly the JSONL members' bytes
	// (absent for a bundle without Parquet tables).
	TablesRead       []string `json:"tables_read,omitempty"`
	TableDigestMatch *bool    `json:"table_digest_match,omitempty"`
	Files            []string `json:"files"`
	Notes            []string `json:"notes"`
}

// ReplayBundle verifies signature/hashes with bounded extraction and re-derives the finding
// and the evidence graph offline from the bundle contents only (no network, no model).
func ReplayBundle(ctx context.Context, call func(ctx context.Context, op string, req, out any) error, zip []byte, trusted []string) (ReplayResult, error) {
	var v struct {
		Manifest struct {
			CaseID string `json:"case_id"`
		} `json:"manifest"`
		Files  map[string]string `json:"files"`
		Signer string            `json:"signer"`
		Tables map[string]struct {
			Table       string `json:"table"`
			Rows        int    `json:"rows"`
			JSONL       string `json:"jsonl"`
			DigestMatch bool   `json:"digest_match"`
		} `json:"tables"`
	}
	res := ReplayResult{}
	if err := call(ctx, "bundle_verify", map[string]any{"zip_b64": base64.StdEncoding.EncodeToString(zip), "trusted_keys": nonNilStr(trusted)}, &v); err != nil {
		return res, Invalid("bundle rejected: %v", AsError(err).Message)
	}
	res.Valid, res.Signer, res.CaseID = true, v.Signer, v.Manifest.CaseID
	// Trust is derived from the actual signer, never from the mere presence of keys.
	for _, k := range trusted {
		res.Trusted = res.Trusted || (k != "" && k == v.Signer)
	}
	if !res.Trusted {
		res.Notes = append(res.Notes, "signature is internally consistent but the signer is not a trusted key")
	}
	for k := range v.Files {
		res.Files = append(res.Files, k)
	}
	// Parquet copies of the tables are read back and used as the replay input; their rows
	// must be byte-identical to the JSONL members (same SHA-256 as listed in the manifest).
	table := func(jsonlPath string) string {
		for path, t := range v.Tables {
			if t.Table != jsonlPath {
				continue
			}
			res.Files = append(res.Files, path)
			res.TablesRead = append(res.TablesRead, path)
			match := t.DigestMatch && (res.TableDigestMatch == nil || *res.TableDigestMatch)
			res.TableDigestMatch = &match
			if !t.DigestMatch {
				res.Notes = append(res.Notes, path+" does not read back to the same rows as "+jsonlPath)
			}
			return t.JSONL
		}
		return v.Files[jsonlPath]
	}
	viewsJSONL, eventsJSONL := table("views.jsonl"), table("events.jsonl")
	sort.Strings(res.Files)
	sort.Strings(res.TablesRead)
	var rp struct {
		Rules        json.RawMessage   `json:"rules"`
		Cutoff       string            `json:"cutoff"`
		Completeness json.RawMessage   `json:"completeness"`
		Parents      map[string]string `json:"parents"`
		Gaps         json.RawMessage   `json:"gaps"`
		LogicalID    string            `json:"logical_id"`
		RuleID       string            `json:"rule_id"`
		Signature    string            `json:"signature"`
		// Case inputs besides the views; a bundle without them replays without them.
		UnknownAtCutoff json.RawMessage `json:"unknown_at_cutoff"`
		Unresolved      json.RawMessage `json:"unresolved"`
		Orphaned        json.RawMessage `json:"orphaned"`
		// Evidence-graph inputs (bundles from earlier builds have none).
		Identity          json.RawMessage `json:"identity"`
		CrosswalkRevision json.RawMessage `json:"crosswalk_revision"`
		InputTruncated    bool            `json:"input_truncated"`
	}
	if err := json.Unmarshal([]byte(v.Files["replay.json"]), &rp); err != nil {
		return res, Invalid("replay.json missing or invalid")
	}
	views := parseJSONL(viewsJSONL)
	var out struct {
		Findings []finding `json:"findings"`
	}
	inputs := map[string]json.RawMessage{"unknown_at_cutoff": rp.UnknownAtCutoff, "unresolved": rp.Unresolved, "orphaned": rp.Orphaned}
	if err := call(ctx, "reconcile", reconcileRequest(rp.Rules, rp.Cutoff, views, rp.Completeness, inputs), &out); err != nil {
		return res, err
	}
	for _, f := range out.Findings {
		if f.LogicalID == rp.LogicalID && f.RuleID == rp.RuleID {
			res.ReproducedCategory = f.Category
			res.FindingReproduced = f.Signature == rp.Signature
		}
	}
	var orig finding
	_ = json.Unmarshal([]byte(v.Files["finding.json"]), &orig)
	var g struct {
		Graph struct {
			Digest string `json:"digest"`
		} `json:"graph"`
	}
	events := parseJSONL(eventsJSONL)
	gin := map[string]any{"events": events, "findings": []json.RawMessage{json.RawMessage(v.Files["finding.json"])}, "gaps": rp.Gaps, "parents": rp.Parents, "focus": []string{rp.LogicalID},
		"input_truncated": rp.InputTruncated}
	for k, raw := range map[string]json.RawMessage{"identity": rp.Identity, "crosswalk_revision": rp.CrosswalkRevision, "completeness": rp.Completeness} {
		if len(raw) > 0 && string(raw) != "null" {
			gin[k] = raw
		}
	}
	if rp.Cutoff != "" {
		gin["cutoff"] = rp.Cutoff
	}
	if err := call(ctx, "graph", gin, &g); err != nil {
		return res, err
	}
	var og struct {
		Digest string `json:"digest"`
	}
	_ = json.Unmarshal([]byte(v.Files["graph.json"]), &og)
	res.GraphDigestMatch = og.Digest != "" && og.Digest == g.Graph.Digest
	if !res.FindingReproduced {
		res.Notes = append(res.Notes, "finding signature not reproduced from bundle views")
	}
	return res, nil
}

func parseJSONL(s string) []json.RawMessage {
	out := []json.RawMessage{}
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, json.RawMessage(l))
		}
	}
	return out
}

// Replay is the authorized service wrapper. Only this deployment's signing key is trusted;
// keys supplied with the request let a foreign bundle be checked for integrity, but a
// signer that matches only such a key is reported with trusted=false.
func (s *Service) Replay(ctx context.Context, zip []byte, suppliedKeys []string) (ReplayResult, error) {
	return s.replayWith(ctx, s.Engine.Call, zip, suppliedKeys)
}

// MaxReplayUpload is the hard cap of an uploaded bundle; MaxConcurrentReplays bounds the
// uploaded-bundle replays one process runs at a time (§17.1, §17.3 server-enforced limits).
const (
	MaxReplayUpload      = 128 << 20
	MaxConcurrentReplays = 2
)

// ReplayUpload replays a bundle uploaded by the caller (POST /v1/bundles/replay). The upload
// is not bound to a project, so the caller must be able to work with bundles somewhere: a
// global administrator, or a member with bundle.export or evidence.read in at least one
// project whose token (if scope-limited) carries the export scope; source-restricted
// connector tokens are refused. The size is capped by MaxReplayBytes, at most
// MaxConcurrentReplays run at once (RESOURCE_LIMIT otherwise), and every replay is audited.
func (s *Service) ReplayUpload(ctx context.Context, zip []byte, suppliedKeys []string) (ReplayResult, error) {
	p := auth.From(ctx)
	if p == nil {
		return ReplayResult{}, auth.ErrUnauthenticated
	}
	if len(p.Sources) > 0 {
		return ReplayResult{}, Denied("a source-restricted token cannot replay bundles")
	}
	if !p.Admin {
		if (p.Kind == "service" || len(p.Scopes) > 0) && !auth.ScopeAllows(p.Scopes, auth.BundleExport) {
			return ReplayResult{}, Denied("replaying a bundle needs the export scope")
		}
		ids, err := s.memberProjects(ctx, p.Subject)
		if err != nil {
			return ReplayResult{}, err
		}
		allowed := false
		for _, id := range ids {
			if s.Authz.Authorize(ctx, p, id, auth.BundleExport) == nil || s.Authz.Authorize(ctx, p, id, auth.EvidenceRead) == nil {
				allowed = true
				break
			}
		}
		if !allowed {
			return ReplayResult{}, Denied("replaying a bundle needs bundle.export or evidence.read in a project")
		}
	}
	if int64(len(zip)) > s.Cfg.MaxReplayBytes {
		return ReplayResult{}, &Error{Code: CodeResourceLimit, Status: 413, Message: "bundle too large: at most " + itoa(int(s.Cfg.MaxReplayBytes>>20)) + " MiB"}
	}
	select {
	case s.replaySlots <- struct{}{}:
		defer func() { <-s.replaySlots }()
	default:
		return ReplayResult{}, &Error{Code: CodeResourceLimit, Status: 429, Message: "too many bundle replays running; retry later"}
	}
	res, err := s.Replay(ctx, zip, suppliedKeys)
	sum := sha256.Sum256(zip)
	target := res.CaseID
	if target == "" {
		target = "upload"
	}
	s.audit(ctx, storage.GlobalProject, "bundle.replay", target, map[string]any{"bytes": len(zip), "sha256": hex.EncodeToString(sum[:]), "valid": res.Valid,
		"trusted": res.Trusted, "supplied_keys": len(suppliedKeys), "failed": err != nil})
	return res, err
}

func (s *Service) replayWith(ctx context.Context, call func(ctx context.Context, op string, req, out any) error, zip []byte, suppliedKeys []string) (ReplayResult, error) {
	if auth.From(ctx) == nil {
		return ReplayResult{}, auth.ErrUnauthenticated
	}
	pk, err := s.PublicKey(ctx)
	if err != nil {
		return ReplayResult{}, err
	}
	accepted := append([]string{pk}, suppliedKeys...)
	res, err := ReplayBundle(ctx, call, zip, accepted)
	if res.Valid && res.Signer != pk {
		res.Trusted = false
		// The flag reports an actual comparison: the signer equals one of the keys the caller
		// supplied. A signer that is neither the deployment key nor a supplied key is not a
		// match (it can only reach here through a verifier that accepted it otherwise).
		res.SignerMatchesSuppliedKey = slices.Contains(suppliedKeys, res.Signer) && res.Signer != ""
		if res.SignerMatchesSuppliedKey {
			res.Notes = append(res.Notes, "signer matches a key supplied with the request, not this deployment's key; not trusted")
		}
	}
	return res, err
}
