package service_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// errSvc2Injected is the failure the fault store returns for a matching call.
var errSvc2Injected = errors.New("svc2: injected metadata store failure")

// svc2Rule fails the call number skip (0-based) of op on kind ("" matches any kind); times
// limits how many matching calls fail (0: every call from skip on).
type svc2Rule struct {
	op, kind    string
	skip, times int
	failed      int
}

// svc2Faults wraps a metadata store and fails selected calls. The authorizer keeps the
// unwrapped store, so only the service's own reads and writes fail.
type svc2Faults struct {
	storage.Store
	mu    sync.Mutex
	rules []*svc2Rule
}

// svc2Wrap installs a fault store in front of svc.Store and returns it.
func svc2Wrap(svc *service.Service) *svc2Faults {
	f := &svc2Faults{Store: svc.Store}
	svc.Store = f
	return f
}

// fail adds a rule failing the skip-th call of op on kind once.
func (f *svc2Faults) fail(op, kind string, skip int) *svc2Faults {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, &svc2Rule{op: op, kind: kind, skip: skip, times: 1})
	return f
}

// always adds a rule failing every call of op on kind.
func (f *svc2Faults) always(op, kind string) *svc2Faults {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = append(f.rules, &svc2Rule{op: op, kind: kind})
	return f
}

func (f *svc2Faults) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rules = nil
}

func (f *svc2Faults) hit(op, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rules {
		if r.op != op || (r.kind != "" && r.kind != kind) {
			continue
		}
		if r.skip > 0 {
			r.skip--
			continue
		}
		if r.times > 0 && r.failed >= r.times {
			continue
		}
		r.failed++
		return errSvc2Injected
	}
	return nil
}

func (f *svc2Faults) Create(ctx context.Context, kind, project, id string, v any) error {
	if err := f.hit("Create", kind); err != nil {
		return err
	}
	return f.Store.Create(ctx, kind, project, id, v)
}

func (f *svc2Faults) Put(ctx context.Context, kind, project, id string, v any) error {
	if err := f.hit("Put", kind); err != nil {
		return err
	}
	return f.Store.Put(ctx, kind, project, id, v)
}

func (f *svc2Faults) Update(ctx context.Context, kind, project, id string, out any, fn func() error) error {
	if err := f.hit("Update", kind); err != nil {
		return err
	}
	return f.Store.Update(ctx, kind, project, id, out, fn)
}

func (f *svc2Faults) Get(ctx context.Context, kind, project, id string, out any) error {
	if err := f.hit("Get", kind); err != nil {
		return err
	}
	return f.Store.Get(ctx, kind, project, id, out)
}

func (f *svc2Faults) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	if err := f.hit("List", kind); err != nil {
		return "", err
	}
	return f.Store.List(ctx, kind, project, q, out)
}

func (f *svc2Faults) Delete(ctx context.Context, kind, project, id string) error {
	if err := f.hit("Delete", kind); err != nil {
		return err
	}
	return f.Store.Delete(ctx, kind, project, id)
}

func (f *svc2Faults) DeleteProject(ctx context.Context, project string) error {
	if err := f.hit("DeleteProject", ""); err != nil {
		return err
	}
	return f.Store.DeleteProject(ctx, project)
}

func (f *svc2Faults) AppendEvents(ctx context.Context, project string, evs []domain.LedgerEvent) (storage.LedgerResult, error) {
	if err := f.hit("AppendEvents", ""); err != nil {
		return storage.LedgerResult{}, err
	}
	return f.Store.AppendEvents(ctx, project, evs)
}

func (f *svc2Faults) ListEvents(ctx context.Context, project string, flt storage.EventFilter) ([]domain.LedgerEvent, error) {
	if err := f.hit("ListEvents", ""); err != nil {
		return nil, err
	}
	return f.Store.ListEvents(ctx, project, flt)
}

func (f *svc2Faults) PurgeEvents(ctx context.Context, project, source string, seqs []int64) (int, error) {
	if err := f.hit("PurgeEvents", ""); err != nil {
		return 0, err
	}
	return f.Store.PurgeEvents(ctx, project, source, seqs)
}

func (f *svc2Faults) CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error {
	if err := f.hit("CommitCheckpoint", ""); err != nil {
		return err
	}
	return f.Store.CommitCheckpoint(ctx, project, cp, expectedSeq)
}

func (f *svc2Faults) AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if err := f.hit("AcquireLease", ""); err != nil {
		return false, err
	}
	return f.Store.AcquireLease(ctx, name, owner, ttl)
}

func (f *svc2Faults) ListAudit(ctx context.Context, project string, afterSeq int64, limit int) ([]domain.AuditEvent, error) {
	if err := f.hit("ListAudit", ""); err != nil {
		return nil, err
	}
	return f.Store.ListAudit(ctx, project, afterSeq, limit)
}

func (f *svc2Faults) AuditCheckpoint(ctx context.Context) (storage.AuditCheckpoint, error) {
	if err := f.hit("AuditCheckpoint", ""); err != nil {
		return storage.AuditCheckpoint{}, err
	}
	return f.Store.AuditCheckpoint(ctx)
}

func (f *svc2Faults) PruneAudit(ctx context.Context, cp storage.AuditCheckpoint) (int, error) {
	if err := f.hit("PruneAudit", ""); err != nil {
		return 0, err
	}
	return f.Store.PruneAudit(ctx, cp)
}

func (f *svc2Faults) RedactAudit(ctx context.Context, seqs []int64) (int, error) {
	if err := f.hit("RedactAudit", ""); err != nil {
		return 0, err
	}
	return f.Store.RedactAudit(ctx, seqs)
}

func (f *svc2Faults) AppendAuditAnchor(ctx context.Context, a storage.AuditAnchor) error {
	if err := f.hit("AppendAuditAnchor", ""); err != nil {
		return err
	}
	return f.Store.AppendAuditAnchor(ctx, a)
}

func (f *svc2Faults) ListAuditAnchors(ctx context.Context) ([]storage.AuditAnchor, error) {
	if err := f.hit("ListAuditAnchors", ""); err != nil {
		return nil, err
	}
	return f.Store.ListAuditAnchors(ctx)
}

func (f *svc2Faults) ClaimIdempotency(ctx context.Context, scope, key, inputHash, jobID string) (string, error) {
	if err := f.hit("ClaimIdempotency", ""); err != nil {
		return "", err
	}
	return f.Store.ClaimIdempotency(ctx, scope, key, inputHash, jobID)
}

func (f *svc2Faults) Backup(ctx context.Context, w io.Writer) error {
	if err := f.hit("Backup", ""); err != nil {
		return err
	}
	return f.Store.Backup(ctx, w)
}

func (f *svc2Faults) Restore(ctx context.Context, r io.Reader) error {
	if err := f.hit("Restore", ""); err != nil {
		return err
	}
	return f.Store.Restore(ctx, r)
}

func (f *svc2Faults) Ping(ctx context.Context) error {
	if err := f.hit("Ping", ""); err != nil {
		return err
	}
	return f.Store.Ping(ctx)
}

// svc2IsInjected reports whether err carries the injected store failure (typed service
// errors keep only its message, so the message is checked as well).
func svc2IsInjected(err error) bool {
	return err != nil && (errors.Is(err, errSvc2Injected) || strings.Contains(err.Error(), errSvc2Injected.Error()))
}

const svc2BadERP = "order_no,line,qty,status,updated_at\n10482,1,10,APPROVED,2026-12-19T10:00:00Z\n10483,1,not-a-number,APPROVED,2026-12-19T10:00:00Z\n"

// SF-FR-8/§8.3: a metadata store failure at any step of a read fails the read with that
// error; a batch whose write failed is never listed.
func TestSvc2IngestStoreFailures(t *testing.T) {
	cases := []struct {
		name, op, kind string
		skip           int
		erp            string
	}{
		{"source read", "Get", storage.KSource, 0, s1ERP},
		{"project salt", "Get", storage.KProject, 0, s1ERP},
		{"cursor", "List", storage.KCheckpoint, 0, s1ERP},
		{"ledger append", "AppendEvents", "", 0, s1ERP},
		{"batch revision source", "Get", storage.KSource, 1, s1ERP},
		{"batch revision history", "List", storage.KBatch, 0, s1ERP},
		{"batch write", "Create", storage.KBatch, 0, s1ERP},
		{"snapshot members", "Put", storage.KSnapshotMembers, 0, s1ERP},
		{"quarantine record", "Create", storage.KQuarantine, 0, svc2BadERP},
		{"quarantine gap", "Create", storage.KGap, 0, svc2BadERP},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := setup(t, c.erp, "")
			f := svc2Wrap(w.svc)
			f.fail(c.op, c.kind, c.skip)
			_, err := w.svc.Ingest(w.alice, w.project, w.erp.ID, 0)
			if !svc2IsInjected(err) {
				t.Fatalf("ingest error = %v, want the injected failure", err)
			}
			f.clear()
			if c.op == "Create" && c.kind == storage.KBatch {
				if bs := m(w.svc.ListBatches(w.alice, w.project, w.erp.ID)); len(bs) != 0 {
					t.Fatalf("a batch whose write failed was listed: %+v", bs)
				}
			}
		})
	}
}

// §8.3: a checkpoint that moved concurrently is a CONFLICT, not a silent overwrite.
func TestSvc2IngestCheckpointConflict(t *testing.T) {
	w := setup(t, s1ERP, "")
	svc2Wrap(w.svc).fail("CommitCheckpoint", "", 0)
	if _, err := w.svc.Ingest(w.alice, w.project, w.erp.ID, 0); code(err) != service.CodeConflict {
		t.Fatalf("checkpoint failure: %v", err)
	}
}

// SF-FR-4: reads of a paused source are refused; state changes are validated and a store
// failure is returned.
func TestSvc2IngestRefusedStates(t *testing.T) {
	w := setup(t, s1ERP, "")
	m(w.svc.SetSourceState(w.alice, w.project, w.erp.ID, domain.SrcPaused))
	if _, err := w.svc.Ingest(w.alice, w.project, w.erp.ID, 0); code(err) != service.CodeConflict {
		t.Fatalf("paused source read: %v", err)
	}
	if _, err := w.svc.SetSourceState(w.alice, w.project, w.erp.ID, "DELETED"); code(err) != service.CodeInvalidInput {
		t.Fatalf("unknown target state: %v", err)
	}
	f := svc2Wrap(w.svc)
	f.fail("Update", storage.KSource, 0)
	if _, err := w.svc.SetSourceState(w.alice, w.project, w.erp.ID, domain.SrcStopped); !svc2IsInjected(err) {
		t.Fatalf("state update failure: %v", err)
	}
	if _, err := w.svc.Ingest(w.bob, w.project, w.erp.ID, 0); err == nil {
		t.Fatal("a reviewer must not read sources")
	}
}

// SF-FR-2: source registration and approval surface conflicts and store failures.
func TestSvc2SourceRegistrationFailures(t *testing.T) {
	w := setup(t, s1ERP, "")
	approver := as(sourceApprover)
	if _, err := w.svc.CreateSource(w.alice, w.project, erpSpec()); code(err) != service.CodeConflict {
		t.Fatalf("duplicate source id: %v", err)
	}
	f := svc2Wrap(w.svc)
	spec := erpSpec()
	spec.SourceID = "erp_two"
	f.fail("Create", storage.KSource, 0)
	if _, err := w.svc.CreateSource(w.alice, w.project, spec); !svc2IsInjected(err) {
		t.Fatalf("create failure: %v", err)
	}
	src := m(w.svc.CreateSource(w.alice, w.project, spec))
	f.fail("Create", storage.KSchemaVersion, 0)
	if _, err := w.svc.ApproveSource(approver, w.project, src.ID); !svc2IsInjected(err) {
		t.Fatalf("schema version record failure: %v", err)
	}
	f.clear()
	m(w.svc.RevokeSource(w.alice, w.project, src.ID))
	if _, err := w.svc.ApproveSource(approver, w.project, src.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("approval of a revoked source: %v", err)
	}
	if _, err := w.svc.Ingest(w.alice, w.project, src.ID, 0); code(err) != service.CodeApprovalRequired {
		t.Fatalf("read of a revoked source: %v", err)
	}
	if _, err := w.svc.SetSourceState(w.alice, w.project, src.ID, domain.SrcStreaming); code(err) != service.CodeApprovalRequired {
		t.Fatalf("streaming a revoked source: %v", err)
	}
}

// SF-FR-2: validation of an approved source records its profile; a store failure there fails
// the validation.
func TestSvc2ValidateSourceProfileFailure(t *testing.T) {
	w := setup(t, s1ERP, "")
	f := svc2Wrap(w.svc)
	f.always("Put", storage.KSourceProfile)
	if _, err := w.svc.ValidateSource(w.alice, w.project, w.erp.ID); !svc2IsInjected(err) {
		t.Fatalf("profile write failure: %v", err)
	}
	f.clear()
	f.fail("Get", storage.KSource, 0)
	if _, err := w.svc.ValidateSource(w.alice, w.project, w.erp.ID); !svc2IsInjected(err) {
		t.Fatalf("source read failure: %v", err)
	}
	f.clear()
	d := m(w.svc.ValidateSource(w.alice, w.project, w.erp.ID))
	if len(d.Fields) == 0 {
		t.Fatalf("validation discovered no fields: %+v", d)
	}
	if _, err := w.svc.GetSourceProfile(as("mallory"), w.project, w.erp.ID); err == nil {
		t.Fatal("a non-member read a source profile")
	}
}

// SF-FR-9: webhook deliveries to unknown, unapproved or paused sources are NOT_FOUND; store
// failures after verification fail the delivery and release the replay key.
func TestSvc2WebhookFailures(t *testing.T) {
	svc := newSvc(t)
	ctx := as("alice")
	prj := m(svc.CreateProject(ctx, service.CreateProject{Name: "wh"}))
	env := sources.ProjectSecretEnvPrefix(prj.ID) + "WH_SVC2"
	t.Setenv(env, "whsec-svc2")
	src := m(svc.CreateSource(ctx, prj.ID, webhookSpec("env://"+env)))
	good := []byte("{\"event_id\":\"e-1\",\"order_id\":\"A1\"}")
	bad := []byte("{\"event_id\":\"e-2\",\"order_id\":\"A2\",\"surprise\":\"x\"}")
	sign := func(b []byte) string { return sources.SignWebhook([]byte("whsec-svc2"), fixed, b) }
	if _, err := svc.ReceiveWebhook(ctx, prj.ID, "src_missing", sign(good), "", good); code(err) != service.CodeNotFound {
		t.Fatalf("unknown source: %v", err)
	}
	if _, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sign(good), "", good); code(err) != service.CodeNotFound {
		t.Fatalf("unapproved source: %v", err)
	}
	approveSrc(t, svc, ctx, prj.ID, src.ID)
	f := svc2Wrap(svc)
	for i, c := range []struct {
		op, kind string
		skip     int
		body     []byte
	}{
		{"Get", storage.KProject, 0, good},
		{"Get", storage.KSource, 1, good},
		{"Create", storage.KGap, 0, bad},
		{"Create", storage.KBatch, 0, good},
	} {
		f.clear()
		f.fail(c.op, c.kind, c.skip)
		if _, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sign(c.body), "", c.body); !svc2IsInjected(err) {
			t.Fatalf("case %d (%s %s): %v", i, c.op, c.kind, err)
		}
	}
	f.clear()
	// The failed deliveries released their replay keys: the retry is accepted (not a replay
	// conflict); events appended before the failed batch write dedup.
	if _, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sign(good), "", good); err != nil {
		t.Fatalf("retry after failures: %v", err)
	}
	m(svc.SetSourceState(ctx, prj.ID, src.ID, domain.SrcPaused))
	if _, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sign(good), "", good); code(err) != service.CodeNotFound {
		t.Fatalf("paused source: %v", err)
	}
}

// §3/SF-FR-2: source operations need project rights; sub-resources of an unknown source or
// of a source outside a restricted token are NOT_FOUND.
func TestSvc2SourceAccessChecks(t *testing.T) {
	w := setup(t, s1ERP, "")
	mallory := as("mallory")
	spec := erpSpec()
	spec.SourceID = "erp_x"
	errs := map[string]error{}
	_, errs["CreateSource"] = w.svc.CreateSource(mallory, w.project, spec)
	_, errs["GetSource"] = w.svc.GetSource(mallory, w.project, w.erp.ID)
	_, errs["ListSources"] = w.svc.ListSources(mallory, w.project)
	_, errs["ApproveSource"] = w.svc.ApproveSource(mallory, w.project, w.erp.ID)
	_, errs["RevokeSource"] = w.svc.RevokeSource(mallory, w.project, w.erp.ID)
	_, errs["SetSourceState"] = w.svc.SetSourceState(mallory, w.project, w.erp.ID, domain.SrcPaused)
	_, errs["ValidateSource"] = w.svc.ValidateSource(mallory, w.project, w.erp.ID)
	_, errs["ListGaps"] = w.svc.ListGaps(mallory, w.project, w.erp.ID)
	_, errs["ListCheckpoints"] = w.svc.ListCheckpoints(mallory, w.project, w.erp.ID)
	_, errs["ListQuarantine"] = w.svc.ListQuarantine(mallory, w.project, w.erp.ID)
	_, errs["ListBatches"] = w.svc.ListBatches(mallory, w.project, w.erp.ID)
	_, errs["ReprocessQuarantine"] = w.svc.ReprocessQuarantine(mallory, w.project, w.erp.ID, service.ReprocessRequest{})
	_, errs["GetQuarantineRaw"] = w.svc.GetQuarantineRaw(mallory, w.project, w.erp.ID, "qr_x")
	for name, err := range errs {
		if err == nil {
			t.Errorf("%s by a non-member succeeded", name)
		}
	}
	for name, err := range map[string]error{
		"ListCheckpoints": func() error { _, err := w.svc.ListCheckpoints(w.alice, w.project, "src_missing"); return err }(),
		"ListQuarantine":  func() error { _, err := w.svc.ListQuarantine(w.alice, w.project, "src_missing"); return err }(),
		"ListBatches":     func() error { _, err := w.svc.ListBatches(w.alice, w.project, "src_missing"); return err }(),
		"ListGaps":        func() error { _, err := w.svc.ListGaps(w.alice, w.project, "src_missing"); return err }(),
	} {
		if code(err) != service.CodeNotFound {
			t.Errorf("%s of an unknown source: %v", name, err)
		}
	}
	restricted := auth.With(context.Background(), &auth.Principal{Subject: "alice", Kind: "user", Sources: []string{w.wms.ID}})
	if _, err := w.svc.GetSource(restricted, w.project, w.erp.ID); code(err) != service.CodeNotFound {
		t.Fatalf("restricted token read another source: %v", err)
	}
	if _, err := w.svc.SetSourceState(restricted, w.project, w.erp.ID, domain.SrcPaused); code(err) != service.CodeNotFound {
		t.Fatalf("restricted token changed another source: %v", err)
	}
	if _, err := w.svc.Ingest(restricted, w.project, w.erp.ID, 0); code(err) != service.CodeNotFound {
		t.Fatalf("restricted token read another source: %v", err)
	}
	if got := m(w.svc.ListSources(restricted, w.project)); len(got) != 1 || got[0].ID != w.wms.ID {
		t.Fatalf("restricted token source list: %+v", got)
	}
}
