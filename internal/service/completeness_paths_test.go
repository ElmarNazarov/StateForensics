package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// pathsGapEnv is a project (owner alice, admin adm, reviewer bob) with one approved source.
func pathsGapEnv(t *testing.T) (*Service, string, domain.Source) {
	t.Helper()
	s := newBareSvc(t)
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	prj, err := s.CreateProject(pathsAs("alice"), CreateProject{Name: "paths-gaps"})
	if err != nil {
		t.Fatal(err)
	}
	for sub, role := range map[string]domain.Role{"adm": domain.RoleAdmin, "bob": domain.RoleReviewer} {
		if err := s.AddMember(pathsAs("alice"), prj.ID, sub, role); err != nil {
			t.Fatal(err)
		}
	}
	src := domain.Source{ID: "src_paths", ProjectID: prj.ID, Spec: domain.SourceSpec{SourceID: "erp"}, Approved: true, CreatedAt: now.Add(-48 * time.Hour)}
	if err := s.Store.Put(context.Background(), storage.KSource, prj.ID, src.ID, src); err != nil {
		t.Fatal(err)
	}
	return s, prj.ID, src
}

func pathsPutGap(t *testing.T, s *Service, project string, g domain.Gap) {
	t.Helper()
	if err := s.Store.Put(context.Background(), storage.KGap, project, g.ID, g); err != nil {
		t.Fatal(err)
	}
}

// Gaps recorded before kinds existed get a kind from their reason and partition.
func TestPathsGapKindFromLegacyFields(t *testing.T) {
	cases := []struct {
		g    domain.Gap
		want string
	}{
		{domain.Gap{Kind: GapCheckpointSkip, Partition: "quarantine"}, GapCheckpointSkip},
		{domain.Gap{Partition: "quarantine"}, GapQuarantine},
		{domain.Gap{Reason: legacyRetentionGapReason}, GapLegacyRetention},
		{domain.Gap{Reason: "batch had conflicting content for offset 4"}, GapLedgerConflict},
		{domain.Gap{Reason: "broker retention deleted offsets"}, GapRetention},
		{domain.Gap{Partition: "set:page-3"}, GapUnreadablePage},
		{domain.Gap{Partition: "0", Reason: "offset jump"}, GapOffsetDiscontinuity},
	}
	for _, c := range cases {
		if got := gapKind(c.g); got != c.want {
			t.Errorf("gapKind(%+v) = %s, want %s", c.g, got, c.want)
		}
	}
}

// An accepted-loss interval only covers cutoffs inside it; a gap resolved by an earlier
// release without a closing read stops counting once it was resolved.
func TestPathsGapEffectIntervals(t *testing.T) {
	k := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	appr := k.Add(-time.Hour)
	att := &domain.GapAttestation{ApprovedAt: &appr, LossFrom: "2026-12-10T00:00:00Z", LossTo: "2026-12-12T00:00:00Z"}
	g := domain.Gap{DetectedAt: k.Add(-2 * time.Hour), Attestation: att}
	for c, want := range map[string]string{"2026-12-09T00:00:00Z": "", "2026-12-11T00:00:00Z": "accepted_loss", "2026-12-13T00:00:00Z": ""} {
		ct, _ := parseRFC(c)
		if got := gapEffect(g, ct, k); got != want {
			t.Errorf("cutoff %s: %q, want %q", c, got, want)
		}
	}
	res := k.Add(-time.Minute)
	legacy := domain.Gap{DetectedAt: k.Add(-2 * time.Hour), Resolved: true, ResolvedAt: &res}
	if got := gapEffect(legacy, k, k); got != "" {
		t.Fatalf("resolved legacy gap: %q", got)
	}
	if got := gapEffect(legacy, k, k.Add(-30*time.Minute)); got != "gap" {
		t.Fatalf("legacy gap before its resolution: %q", got)
	}
	if got := gapEffect(domain.Gap{DetectedAt: k.Add(time.Hour)}, k, k); got != "" {
		t.Fatalf("gap not yet known: %q", got)
	}
}

// The completeness model per read kind (section 8.3): only a complete read yields
// "complete"; failed reads, watermarks without progress, partial and heuristic reads do not.
func TestPathsSourceCompletenessStatuses(t *testing.T) {
	s := newBareSvc(t)
	k := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	c := k.Add(-time.Hour)
	base := domain.Source{ID: "s", CreatedAt: k.Add(-48 * time.Hour)}
	hist := func(read, wm string) []domain.CompletenessState {
		return []domain.CompletenessState{
			{ID: "b", RecordedAt: k.Add(-2 * time.Hour), Completeness: read, Watermark: wm},
			{ID: "a", RecordedAt: k.Add(-2 * time.Hour), Completeness: "declared-complete"},
		}
	}
	cases := []struct {
		name string
		src  func() domain.Source
		hist []domain.CompletenessState
		want string
	}{
		{"watermark without progress", func() domain.Source { return base }, hist("offset-watermark", ""), "partial"},
		{"watermark", func() domain.Source { return base }, hist("watermark", "2026-12-19T09:00:00Z"), "watermark"},
		{"snapshot in progress", func() domain.Source { return base }, hist("snapshot-in-progress", ""), "partial"},
		{"partial", func() domain.Source { return base }, hist("partial", ""), "partial"},
		{"heuristic", func() domain.Source { return base }, hist("heuristic", "x"), "heuristic"},
		{"unrecognised read", func() domain.Source { return base }, hist("mystery", ""), "unknown"},
		{"complete but spec says otherwise", func() domain.Source {
			x := base
			x.Spec.Completeness = "heuristic"
			x.Spec.Time.AllowedLateSeconds = 5
			return x
		}, hist("declared-complete", ""), "unknown"},
		{"no history, failed with code", func() domain.Source {
			x := base
			x.State, x.LastErrorCode = domain.SrcFailed, "UNAVAILABLE"
			return x
		}, nil, "infra_error"},
		{"no history, failed without code", func() domain.Source {
			x := base
			x.LastError = "boom"
			return x
		}, nil, "unknown"},
		{"source created after the knowledge time", func() domain.Source {
			x := base
			x.CreatedAt = k.Add(time.Hour)
			return x
		}, nil, "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := s.sourceCompleteness(tc.src(), tc.hist, nil, c, k)
			if m["status"] != tc.want {
				t.Fatalf("status = %v, want %s (%v)", m["status"], tc.want, m)
			}
		})
	}
	// Ties in recording time are broken by id: "b" is the latest entry.
	m := s.sourceCompleteness(base, hist("partial", ""), nil, c, k)
	if m["status"] != "partial" {
		t.Fatalf("tie-break: %v", m)
	}
	lateSrc := base
	lateSrc.Spec.Time.AllowedLateSeconds = 7
	if m := s.sourceCompleteness(lateSrc, nil, nil, c, k); m["allowed_late_ms"] != 7000 {
		t.Fatalf("allowed lateness: %v", m)
	}
}

// completenessAt validates the cutoff, reports revoked sources as unavailable and surfaces
// store failures.
func TestPathsCompletenessAtInputs(t *testing.T) {
	s, prj, src := pathsGapEnv(t)
	ctx := context.Background()
	if _, _, err := s.completenessFor(ctx, prj, []string{"erp"}, "yesterday"); pathsCode(err) != CodeInvalidInput {
		t.Fatalf("bad cutoff: %v", err)
	}
	rev := src
	rev.ID, rev.Spec.SourceID, rev.Revoked = "src_paths_rev", "old", true
	if err := s.Store.Put(ctx, storage.KSource, prj, rev.ID, rev); err != nil {
		t.Fatal(err)
	}
	m, missing, err := s.completenessFor(ctx, prj, []string{"erp", "old"}, "2026-12-19T10:00:00Z")
	if err != nil || len(missing) != 1 || missing[0] != "old" || m["old"].(map[string]any)["status"] != "unavailable" {
		t.Fatalf("revoked source: %v %v %v", m, missing, err)
	}
	f := pathsFaults(s)
	for _, kind := range []string{storage.KSource, storage.KCompletenessState, storage.KGap} {
		f.set("list:"+kind, errPathsStore)
		if _, _, err := s.completenessFor(ctx, prj, []string{"erp"}, "2026-12-19T10:00:00Z"); !errors.Is(err, errPathsStore) {
			t.Fatalf("list %s failure: %v", kind, err)
		}
		f.set("list:"+kind, nil)
	}
}

// Gaps close only by a full read started after detection; attestations are four-eyes and
// bounded; every refusal is explicit.
func TestPathsGapResolutionAndAttestation(t *testing.T) {
	s, prj, src := pathsGapEnv(t)
	ctx := context.Background()
	adm, alice := pathsAs("adm"), pathsAs("alice")
	det := s.Now().Add(-time.Hour)
	pathsPutGap(t, s, prj, domain.Gap{ID: "gap_open", SourceID: src.ID, Source: "erp", Partition: "0", DetectedAt: det})

	if _, err := s.ResolveGap(pathsAs("bob"), prj, "gap_open", ""); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("reviewer resolving: %v", err)
	}
	if _, err := s.ResolveGap(adm, prj, "gap_missing", ""); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing gap: %v", err)
	}
	_, err := s.ResolveGap(adm, prj, "gap_open", "note")
	if pathsCode(err) != CodeConflict || !strings.Contains(err.Error(), "read of the source in full") {
		t.Fatalf("no closing read: %v", err)
	}
	// A full read before detection does not close it; one after does.
	for _, b := range []domain.IngestBatch{
		{ID: "bat_before", SourceID: src.ID, FullRead: true, CreatedAt: det.Add(-time.Minute)},
		{ID: "bat_after", SourceID: src.ID, FullRead: true, CreatedAt: det.Add(time.Minute)},
	} {
		if err := s.Store.Put(ctx, storage.KBatch, prj, b.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	f := pathsFaults(s)
	f.set("list:"+storage.KBatch, errPathsStore)
	if _, err := s.ResolveGap(adm, prj, "gap_open", ""); !errors.Is(err, errPathsStore) {
		t.Fatalf("batch list failure: %v", err)
	}
	f.set("list:"+storage.KBatch, nil)
	f.set("update:"+storage.KGap, errPathsStore)
	if _, err := s.ResolveGap(adm, prj, "gap_open", ""); !errors.Is(err, errPathsStore) {
		t.Fatalf("close failure: %v", err)
	}
	f.set("update:"+storage.KGap, nil)
	g, err := s.ResolveGap(adm, prj, "gap_open", "re-read")
	if err != nil || g.ClosedByBatch != "bat_after" || g.ResolvedBy != "adm" || g.ClosedAt == nil {
		t.Fatalf("resolve: %+v %v", g, err)
	}
	again, err := s.ResolveGap(adm, prj, "gap_open", "")
	if err != nil || again.ClosedByBatch != "bat_after" {
		t.Fatalf("resolving a closed gap is a no-op: %+v %v", again, err)
	}

	// Attestation.
	pathsPutGap(t, s, prj, domain.Gap{ID: "gap_loss", SourceID: src.ID, Source: "erp", Partition: "1", DetectedAt: s.Now().Add(-time.Minute)})
	if _, err := s.AttestGap(pathsAs("bob"), prj, "gap_loss", GapAttestRequest{Evidence: "x", LossFrom: "2026-12-01T00:00:00Z"}); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("reviewer attesting: %v", err)
	}
	for _, req := range []GapAttestRequest{
		{Evidence: " ", LossFrom: "2026-12-01T00:00:00Z"},
		{Evidence: "broker log", LossFrom: "1 Dec"},
		{Evidence: "broker log", LossFrom: "2026-12-01T00:00:00Z", LossTo: "later"},
		{Evidence: "broker log", LossFrom: "2026-12-01T00:00:00Z", LossTo: "2026-11-01T00:00:00Z"},
	} {
		if _, err := s.AttestGap(adm, prj, "gap_loss", req); pathsCode(err) != CodeInvalidInput {
			t.Fatalf("attest %+v: %v", req, err)
		}
	}
	if _, err := s.AttestGap(adm, prj, "gap_open", GapAttestRequest{Evidence: "e", LossFrom: "2026-12-01T00:00:00Z"}); pathsCode(err) != CodeConflict {
		t.Fatalf("attesting a closed gap: %v", err)
	}
	if _, err := s.ApproveGapAttestation(adm, prj, "gap_loss", ""); pathsCode(err) != CodeConflict {
		t.Fatalf("approving without a request: %v", err)
	}
	if _, err := s.AttestGap(adm, prj, "gap_loss", GapAttestRequest{Evidence: "broker log", LossFrom: "2026-12-01T00:00:00Z", LossTo: "2026-12-02T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ApproveGapAttestation(pathsAs("bob"), prj, "gap_loss", ""); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("reviewer approving: %v", err)
	}
	if _, err := s.ApproveGapAttestation(adm, prj, "gap_loss", ""); pathsCode(err) != CodeApprovalRequired {
		t.Fatalf("requester approving: %v", err)
	}
	g, err = s.ApproveGapAttestation(alice, prj, "gap_loss", "ok")
	if err != nil || g.Attestation.ApprovedBy != "alice" || !g.Resolved {
		t.Fatalf("approve: %+v %v", g, err)
	}
	if _, err := s.ApproveGapAttestation(alice, prj, "gap_loss", ""); pathsCode(err) != CodeConflict {
		t.Fatalf("second approval: %v", err)
	}
	if _, err := s.AttestGap(adm, prj, "gap_loss", GapAttestRequest{Evidence: "e", LossFrom: "2026-12-01T00:00:00Z"}); pathsCode(err) != CodeConflict {
		t.Fatalf("re-attesting an approved gap: %v", err)
	}
}

// closeGapsByReRead skips closed and released gaps and surfaces store failures.
func TestPathsCloseGapsByReReadFailures(t *testing.T) {
	s, prj, src := pathsGapEnv(t)
	ctx := context.Background()
	det := s.Now().Add(-time.Hour)
	pathsPutGap(t, s, prj, domain.Gap{ID: "gap_a", SourceID: src.ID, DetectedAt: det})
	pathsPutGap(t, s, prj, domain.Gap{ID: "gap_released", SourceID: src.ID, DetectedAt: det, Resolved: true})
	if err := s.Store.Put(ctx, storage.KBatch, prj, "bat_full", domain.IngestBatch{ID: "bat_full", SourceID: src.ID, FullRead: true, CreatedAt: det.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	f := pathsFaults(s)
	for _, key := range []string{"list:" + storage.KGap, "list:" + storage.KBatch, "update:" + storage.KGap} {
		f.set(key, errPathsStore)
		if err := s.closeGapsByReRead(ctx, prj, src.ID); !errors.Is(err, errPathsStore) {
			t.Fatalf("%s: %v", key, err)
		}
		f.set(key, nil)
	}
	if err := s.closeGapsByReRead(ctx, prj, src.ID); err != nil {
		t.Fatal(err)
	}
	var g domain.Gap
	_ = s.Store.Get(ctx, storage.KGap, prj, "gap_released", &g)
	if g.ClosedAt != nil {
		t.Fatal("a gap released earlier must not be re-closed")
	}
	_ = s.Store.Get(ctx, storage.KGap, prj, "gap_a", &g)
	if g.ClosedByBatch != "bat_full" {
		t.Fatalf("gap_a: %+v", g)
	}
}

// Checkpoint resets (SF-FR-38) validate the request, refuse during a read, open a skip gap
// when moving forward and report concurrent moves.
func TestPathsResetCheckpointRules(t *testing.T) {
	s, prj, src := pathsGapEnv(t)
	ctx := context.Background()
	adm := pathsAs("adm")
	if _, err := s.ResetCheckpoint(pathsAs("bob"), prj, src.ID, CheckpointResetRequest{Partition: "0", To: "start"}); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("reviewer: %v", err)
	}
	if _, err := s.ResetCheckpoint(adm, prj, "src_missing", CheckpointResetRequest{Partition: "0", To: "start"}); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing source: %v", err)
	}
	for _, req := range []CheckpointResetRequest{
		{To: "start"},
		{Partition: "0", To: "start", Cursor: "5"},
		{Partition: "0", To: "cursor"},
		{Partition: "0", To: "cursor", Cursor: "gap:1"},
		{Partition: "0", To: "end"},
	} {
		if _, err := s.ResetCheckpoint(adm, prj, src.ID, req); pathsCode(err) != CodeInvalidInput {
			t.Fatalf("%+v: %v", req, err)
		}
	}
	// Resetting a partition that was never read to the start changes nothing.
	r, err := s.ResetCheckpoint(adm, prj, src.ID, CheckpointResetRequest{Partition: "0", To: "start"})
	if err != nil || r.Changed {
		t.Fatalf("no-op reset: %+v %v", r, err)
	}
	f := pathsFaults(s)
	f.set("list:"+storage.KCheckpoint, errPathsStore)
	if _, err := s.ResetCheckpoint(adm, prj, src.ID, CheckpointResetRequest{Partition: "0", To: "cursor", Cursor: "5"}); !errors.Is(err, errPathsStore) {
		t.Fatalf("cursor load failure: %v", err)
	}
	f.set("list:"+storage.KCheckpoint, nil)
	f.set("create:"+storage.KGap, errPathsStore)
	if _, err := s.ResetCheckpoint(adm, prj, src.ID, CheckpointResetRequest{Partition: "0", To: "cursor", Cursor: "5"}); !errors.Is(err, errPathsStore) {
		t.Fatalf("gap write failure: %v", err)
	}
	f.set("create:"+storage.KGap, nil)
	f.set("commit:*", errPathsStore)
	if _, err := s.ResetCheckpoint(adm, prj, src.ID, CheckpointResetRequest{Partition: "0", To: "cursor", Cursor: "5"}); pathsCode(err) != CodeConflict {
		t.Fatalf("concurrent move: %v", err)
	}
	f.set("commit:*", nil)
	busy := src
	busy.State = domain.SrcSnapshotting
	if err := s.Store.Put(ctx, storage.KSource, prj, src.ID, busy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetCheckpoint(adm, prj, src.ID, CheckpointResetRequest{Partition: "0", To: "cursor", Cursor: "5"}); pathsCode(err) != CodeConflict {
		t.Fatalf("reset during a read: %v", err)
	}
}
