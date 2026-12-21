package service_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SF-FR-02/SF-FR-04: a spec whose keys declare several entity types must say which type each
// record has: scope.entityType, or scope.entityTypeMap over its tables/topics/entity sets.
func TestValidateSpecRequiresDeterministicEntityType(t *testing.T) {
	base := func() domain.SourceSpec {
		s := sqlSpec("prj")
		s.Keys = map[string][]string{"order_line": {"order_no", "line"}, "order": {"order_no"}}
		s.Scope = domain.SourceScope{Tables: []string{"order_lines", "orders"}}
		return s
	}
	s := base()
	if msg := service.ValidateSpec(s)["scope.entityType"]; !strings.Contains(msg, "several entity types") {
		t.Fatalf("multi-type spec without entity type accepted: %v", service.ValidateSpec(s))
	}
	s.Scope.EntityType = "shipment"
	if _, bad := service.ValidateSpec(s)["scope.entityType"]; !bad {
		t.Fatal("scope.entityType that is not a key of keys accepted")
	}
	s = base()
	s.Scope.EntityTypeMap = map[string]string{"order_lines": "order_line"}
	if msg := service.ValidateSpec(s)["scope.entityTypeMap"]; !strings.Contains(msg, "orders") {
		t.Fatalf("table without an entity type accepted: %v", service.ValidateSpec(s))
	}
	s.Scope.EntityTypeMap["orders"] = "order"
	if errs := service.ValidateSpec(s); len(errs) != 0 {
		t.Fatalf("complete table mapping rejected: %v", errs)
	}
	s.Scope.EntityTypeMap["invoices"] = "order"
	if msg := service.ValidateSpec(s)["scope.entityTypeMap"]; !strings.Contains(msg, "invoices") {
		t.Fatalf("mapping of a table outside the scope accepted: %v", service.ValidateSpec(s))
	}
	s = base()
	s.Scope.EntityTypeMap = map[string]string{"order_lines": "order_line", "orders": "shipment"}
	if _, bad := service.ValidateSpec(s)["scope.entityTypeMap"]; !bad {
		t.Fatal("mapping to an undeclared entity type accepted")
	}
	// A CSV file has no tables to route by: several types need scope.entityType.
	c := erpSpec()
	c.Scope.EntityType = ""
	c.Keys["order"] = []string{"order_no"}
	if _, bad := service.ValidateSpec(c)["scope.entityType"]; !bad {
		t.Fatal("csv spec with several key types and no entity type accepted")
	}
	c.Scope.EntityTypeMap = map[string]string{"erp_order_lines.csv": "order_line"}
	if _, bad := service.ValidateSpec(c)["scope.entityTypeMap"]; !bad {
		t.Fatal("entityTypeMap on an adapter without tables/topics/entity sets accepted")
	}
	// One key type needs no declaration.
	one := erpSpec()
	one.Scope.EntityType = ""
	if errs := service.ValidateSpec(one); len(errs) != 0 {
		t.Fatalf("single-type spec rejected: %v", errs)
	}
}

// sourceApprover is the project member who approves sources in tests: the source owner's
// approval is four-eyes, so the registrant cannot approve their own source.
const sourceApprover = "src-approver"

// approveSrc approves a source as a second project admin (the four-eyes source owner).
func approveSrc(t *testing.T, svc *service.Service, author context.Context, project, id string) domain.Source {
	t.Helper()
	if err := svc.AddMember(author, project, sourceApprover, domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	src, err := svc.ApproveSource(as(sourceApprover), project, id)
	if err != nil {
		t.Fatalf("approve source: %v", err)
	}
	return src
}

// auditStates returns the from→to pairs of the source.state audit events of one source.
func auditStates(t *testing.T, svc *service.Service, project, id string) []string {
	t.Helper()
	evs := m(svc.Audit(as("alice"), project, 0, 10000))
	var out []string
	for _, e := range evs {
		if e.Action != "source.state" || e.Object != id {
			continue
		}
		var d struct{ From, To string }
		_ = json.Unmarshal(e.Detail, &d)
		out = append(out, d.From+">"+d.To)
	}
	return out
}

// Admitted limit (source approval): the registrant of a source cannot approve its read
// scopes; another member with source.approve must. A deployment that allows self-approval
// (local personal mode) permits it and audits it as self-approved, as for rule sets.
func TestSourceApprovalIsFourEyes(t *testing.T) {
	svc := newSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "four-eyes"}))
	src := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	if src.CreatedBy != "alice" {
		t.Fatalf("registrant not recorded: %q", src.CreatedBy)
	}
	if _, err := svc.ApproveSource(alice, prj.ID, src.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("registrant approved their own source: %v", err)
	}
	if got := m(svc.GetSource(alice, prj.ID, src.ID)); got.Approved {
		t.Fatal("source approved by its registrant")
	}
	got := approveSrc(t, svc, alice, prj.ID, src.ID)
	if !got.Approved || got.ApprovedBy != sourceApprover {
		t.Fatalf("second member approval: %+v", got)
	}
	svc.Cfg.AllowSelfApproval = true
	other := wmsSpec()
	own := m(svc.CreateSource(alice, prj.ID, other))
	m(svc.ApproveSource(alice, prj.ID, own.ID))
	self := false
	for _, e := range m(svc.Audit(alice, prj.ID, 0, 1000)) {
		if e.Action == "source.approve" && e.Object == own.ID && strings.Contains(string(e.Detail), `"self_approved":true`) {
			self = true
		}
	}
	if !self {
		t.Fatal("self-approval allowed by the deployment is not audited as self_approved")
	}
}

// SF-FR-02 (source lifecycle): validation runs in VALIDATING and returns to the state it
// came from; a read that quarantines records leaves the source QUARANTINED until the
// quarantine gap is resolved; transitions outside the lifecycle table are refused.
func TestSourceLifecycleValidatingAndQuarantined(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "erp_order_lines.csv", s1ERP)
	put(t, dir, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z","undeclared":"x"}
`)
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "lifecycle"}))
	src := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	approveSrc(t, svc, alice, prj.ID, src.ID)
	m(svc.ValidateSource(alice, prj.ID, src.ID))
	if got := auditStates(t, svc, prj.ID, src.ID); strings.Join(got, ",") != "CREATED>VALIDATING,VALIDATING>CREATED" {
		t.Fatalf("validation states: %v", got)
	}
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r.Batch.Quarantined != 1 {
		t.Fatalf("expected a quarantined record: %+v", r.Batch)
	}
	if got := m(svc.GetSource(alice, prj.ID, src.ID)); got.State != domain.SrcQuarantined {
		t.Fatalf("source after a quarantining read: %s", got.State)
	}
	if _, err := svc.SetSourceState(alice, prj.ID, src.ID, domain.SrcStopped); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetSourceState(alice, prj.ID, src.ID, domain.SrcPaused); code(err) != service.CodeConflict {
		t.Fatalf("STOPPED -> PAUSED is not in the lifecycle table but was accepted: %v", err)
	}
	m(svc.SetSourceState(alice, prj.ID, src.ID, domain.SrcStreaming))
	// A gap is closed only by a later full read (ADR-0004): the corrected export is read in full.
	put(t, dir, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
`)
	svc.Now = func() time.Time { return fixed.Add(time.Hour) }
	m(svc.Ingest(alice, prj.ID, src.ID, 0))
	for _, g := range m(svc.ListGaps(alice, prj.ID, src.ID)) {
		m(svc.ResolveGap(as(sourceApprover), prj.ID, g.ID, "reviewed"))
	}
	if got := m(svc.GetSource(alice, prj.ID, src.ID)); got.State != domain.SrcStreaming {
		t.Fatalf("streaming source after gap resolution: %s", got.State)
	}
	// A snapshot (file) source leaves QUARANTINED when its quarantine gap is resolved.
	erp := m(svc.CreateSource(alice, prj.ID, func() domain.SourceSpec {
		s := erpSpec()
		s.Fields = map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}}
		return s
	}()))
	approveSrc(t, svc, alice, prj.ID, erp.ID)
	if r := m(svc.Ingest(alice, prj.ID, erp.ID, 0)); r.Batch.Quarantined == 0 {
		t.Fatalf("undeclared status column must quarantine: %+v", r.Batch)
	}
	if got := m(svc.GetSource(alice, prj.ID, erp.ID)); got.State != domain.SrcQuarantined {
		t.Fatalf("file source after a quarantining read: %s", got.State)
	}
	put(t, dir, "erp_order_lines.csv", "order_no,line,qty\n10482,1,10\n10483,1,5\n")
	svc.Now = func() time.Time { return fixed.Add(2 * time.Hour) }
	m(svc.Ingest(alice, prj.ID, erp.ID, 0))
	for _, g := range m(svc.ListGaps(alice, prj.ID, erp.ID)) {
		m(svc.ResolveGap(as(sourceApprover), prj.ID, g.ID, "reviewed"))
	}
	if got := m(svc.GetSource(alice, prj.ID, erp.ID)); got.State != domain.SrcCreated {
		t.Fatalf("file source after its quarantine gap was resolved: %s", got.State)
	}
}

// SF-FR-02 (source lifecycle): a stop requested while a snapshot is being read moves the
// source to STOPPING; the read ends after the page in progress (its checkpoint committed,
// completeness partial) and the source becomes STOPPED, which refuses further reads.
func TestSourceStopDuringSnapshotGoesThroughStopping(t *testing.T) {
	svc := newSvc(t)
	svc.Env.AllowHosts = []string{"db.test"}
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "stopping"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"ERPDSN", "postgres://ro:synthetic@db.test:5432/erp")
	src := m(svc.CreateSource(alice, prj.ID, sqlSpec(prj.ID)))
	approveSrc(t, svc, alice, prj.ID, src.ID)
	stateDuringRead := ""
	defer sources.SetSQLSnapshotForTest(func() ([]map[string]*string, map[string]string) {
		got := m(svc.SetSourceState(alice, prj.ID, src.ID, domain.SrcStopped))
		stateDuringRead = got.State
		rows := make([]map[string]*string, 0, 6000)
		for i := 0; i < 6000; i++ {
			no, line, qty := fmt.Sprint(100000+i), "1", "1"
			rows = append(rows, map[string]*string{"order_no": &no, "line": &line, "qty": &qty})
		}
		return rows, map[string]string{"pg_snapshot": "1:1:"}
	})()
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if stateDuringRead != domain.SrcStopping {
		t.Fatalf("stop during a snapshot read: state %q, want STOPPING", stateDuringRead)
	}
	if r.Pages != 1 || r.Completeness != "partial" {
		t.Fatalf("read did not stop after the page in progress: pages=%d completeness=%s", r.Pages, r.Completeness)
	}
	if got := m(svc.GetSource(alice, prj.ID, src.ID)); got.State != domain.SrcStopped {
		t.Fatalf("source after the stopped read: %s", got.State)
	}
	if _, err := svc.Ingest(alice, prj.ID, src.ID, 0); code(err) != service.CodeConflict {
		t.Fatalf("read of a STOPPED source: %v", err)
	}
	if got := strings.Join(auditStates(t, svc, prj.ID, src.ID), ","); !strings.Contains(got, "SNAPSHOTTING>STOPPING") || !strings.Contains(got, "STOPPING>STOPPED") {
		t.Fatalf("lifecycle audit: %s", got)
	}
}

// ledgerCount returns the number of ledger events of a source.
func ledgerCount(t *testing.T, svc *service.Service, project, source string) int {
	t.Helper()
	evs, err := svc.Store.ListEvents(context.Background(), project, storage.EventFilter{Sources: []string{source}})
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// membershipManifest returns the lines of a SQL snapshot batch's membership manifest.
func membershipManifest(t *testing.T, svc *service.Service, project string, b domain.IngestBatch) []string {
	t.Helper()
	var art domain.Artifact
	if err := svc.Store.Get(context.Background(), storage.KArtifact, project, b.Boundary["membership_artifact"], &art); err != nil {
		t.Fatalf("membership artifact of batch %s: %v", b.ID, err)
	}
	if art.Digest != b.Boundary["membership_digest"] || art.Classification != "sanitized" {
		t.Fatalf("membership artifact %+v does not match the batch boundary %v", art, b.Boundary)
	}
	raw, err := svc.CAS.Get(context.Background(), art.Classification, art.Digest)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

func countPrefix(lines []string, p string) int {
	n := 0
	for _, l := range lines {
		if strings.HasPrefix(l, p) {
			n++
		}
	}
	return n
}

// sql-snapshot-ledger-growth: a SQL snapshot read appends only new or changed rows; unchanged
// rows are recorded in the read's membership manifest (with row digests) and keep their
// snapshot membership, so absence semantics are unchanged; rows gone from a complete snapshot
// are listed as explicit deletions and become absent; a row that comes back is appended again.
func TestSQLSnapshotAppendsOnlyNewOrChangedRows(t *testing.T) {
	svc := newSvc(t)
	svc.Env.AllowHosts = []string{"db.test"}
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "sql-dedup"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"ERPDSN", "postgres://ro:synthetic@db.test:5432/erp")
	src := m(svc.CreateSource(alice, prj.ID, sqlSpec(prj.ID)))
	approveSrc(t, svc, alice, prj.ID, src.ID)
	rows := map[string]string{"10482": "10", "10483": "5", "10484": "1"}
	defer sources.SetSQLSnapshotForTest(func() ([]map[string]*string, map[string]string) {
		var out []map[string]*string
		for _, no := range []string{"10482", "10483", "10484"} {
			if q, ok := rows[no]; ok {
				no, line, q := no, "1", q
				out = append(out, map[string]*string{"order_no": &no, "line": &line, "qty": &q})
			}
		}
		return out, map[string]string{"pg_snapshot": "100:100:"}
	})()
	members := func() []string {
		var sm struct {
			Keys []string `json:"keys"`
		}
		if err := svc.Store.Get(context.Background(), storage.KSnapshotMembers, prj.ID, src.ID, &sm); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, k := range sm.Keys {
			out = append(out, strings.Split(strings.Split(k, "\x1f")[1], "\x1f")[0])
		}
		return out
	}
	read := func(h int) domain.IngestBatch {
		svc.Now = func() time.Time { return fixed.Add(time.Duration(h) * time.Hour) }
		r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
		if r.Batch.Conflicts != 0 || r.Batch.Quarantined != 0 || len(r.Gaps) != 0 {
			t.Fatalf("read %d: %+v gaps=%d", h, r.Batch, len(r.Gaps))
		}
		return r.Batch
	}
	b := read(0)
	if b.Accepted != 3 || b.Unchanged != 0 || ledgerCount(t, svc, prj.ID, "erp") != 3 {
		t.Fatalf("first read: %+v", b)
	}
	b = read(1)
	if b.Accepted != 0 || b.Unchanged != 3 || ledgerCount(t, svc, prj.ID, "erp") != 3 {
		t.Fatalf("identical re-read must not grow the ledger: %+v, %d events", b, ledgerCount(t, svc, prj.ID, "erp"))
	}
	if man := membershipManifest(t, svc, prj.ID, b); countPrefix(man, "row\t") != 3 || countPrefix(man, "deleted\t") != 0 {
		t.Fatalf("membership manifest of the unchanged read: %v", man)
	}
	if got := strings.Join(members(), ","); got != "10482,10483,10484" {
		t.Fatalf("unchanged rows must stay snapshot members: %s", got)
	}
	rows["10482"] = "7"
	delete(rows, "10484")
	b = read(2)
	if b.Accepted != 1 || b.Unchanged != 1 || b.Deleted != 1 || ledgerCount(t, svc, prj.ID, "erp") != 4 {
		t.Fatalf("changed and deleted rows: %+v, %d events", b, ledgerCount(t, svc, prj.ID, "erp"))
	}
	if man := membershipManifest(t, svc, prj.ID, b); countPrefix(man, "row\t") != 2 || countPrefix(man, "deleted\t") != 1 {
		t.Fatalf("membership manifest with a deletion: %v", man)
	}
	if got := strings.Join(members(), ","); got != "10482,10483" {
		t.Fatalf("a deleted row must leave the snapshot membership (absence): %s", got)
	}
	if q := latestQty(t, svc, prj.ID, "erp"); q["10482"] != "7" || q["10483"] != "5" {
		t.Fatalf("latest ledger state %v", q)
	}
	rows["10484"] = "1"
	b = read(3)
	if b.Accepted != 1 || b.Unchanged != 2 || ledgerCount(t, svc, prj.ID, "erp") != 5 {
		t.Fatalf("a returning row must be observed again: %+v", b)
	}
}

// schema-version-history-missing: a record of a schema version the source has not approved is
// quarantined; an approved (four-eyes) revision adds the version without losing checkpoints or
// history, the quarantined record can then be reprocessed, records of the older version are
// still accepted, and an unknown version stays quarantined.
func TestSchemaVersionAcceptedAfterApprovedRevisionQuarantinedBefore(t *testing.T) {
	dir := t.TempDir()
	lines := []string{`{"event_id":"E-1","id":"O-1","qty":"1","sv":"v1"}`, `{"event_id":"E-2","id":"O-2","qty":"2","priority":"high","sv":"v2"}`}
	put(t, dir, "orders.jsonl", strings.Join(lines, "\n")+"\n")
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "schema-history"}))
	spec := domain.SourceSpec{SourceID: "shop", Adapter: "jsonl-v1", Location: "orders.jsonl", SchemaVersion: "v1", SchemaVersionField: "sv",
		Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"id"}},
		Fields: map[string]domain.FieldDef{"id": {Type: "id"}, "qty": {Type: "integer"}}, EventID: domain.EventIDSpec{Field: "event_id"}}
	src := m(svc.CreateSource(alice, prj.ID, spec))
	approveSrc(t, svc, alice, prj.ID, src.ID)
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	qs := m(svc.ListQuarantine(alice, prj.ID, src.ID))
	if r.Batch.Accepted != 1 || r.Batch.Quarantined != 1 || len(qs) != 1 || qs[0].Reason != "unknown_schema_version" || qs[0].SchemaVersion != "v2" {
		t.Fatalf("before approval the v2 record must be quarantined: %+v %+v", r.Batch, qs)
	}
	cps := len(m(svc.ListCheckpoints(alice, prj.ID, src.ID)))
	if vs := m(svc.ListSchemaVersions(alice, prj.ID, src.ID)); len(vs) != 1 || vs[0].Version != "v1" || vs[0].ApprovedBy != sourceApprover {
		t.Fatalf("schema versions after approval: %+v", vs)
	}
	// An incompatible revision (a field retyped) is refused under the backward rule.
	bad := spec
	bad.SchemaVersion, bad.Fields = "v2", map[string]domain.FieldDef{"id": {Type: "id"}, "qty": {Type: "string"}, "priority": {Type: "string"}}
	if _, err := svc.ProposeSourceRevision(alice, prj.ID, src.ID, service.ProposeRevision{Spec: bad}); code(err) != service.CodeInvalidInput {
		t.Fatalf("incompatible revision accepted: %v", err)
	}
	// Changing fields without a new version is refused: an approved version is immutable.
	same := spec
	same.Fields = map[string]domain.FieldDef{"id": {Type: "id"}, "qty": {Type: "integer"}, "priority": {Type: "string"}}
	if _, err := svc.ProposeSourceRevision(alice, prj.ID, src.ID, service.ProposeRevision{Spec: same}); code(err) != service.CodeInvalidInput {
		t.Fatalf("redefinition of an approved version accepted: %v", err)
	}
	next := same
	next.SchemaVersion = "v2"
	rev := m(svc.ProposeSourceRevision(alice, prj.ID, src.ID, service.ProposeRevision{Spec: next, Reason: "priority column added"}))
	if _, err := svc.ApproveSourceRevision(alice, prj.ID, src.ID, rev.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("revision approved by its author: %v", err)
	}
	// Still quarantined while the revision is only proposed (a changed file is read again).
	lines = append(lines, `{"event_id":"E-4","id":"O-4","qty":"4","priority":"low","sv":"v2"}`)
	put(t, dir, "orders.jsonl", strings.Join(lines, "\n")+"\n")
	if r := m(svc.Ingest(alice, prj.ID, src.ID, 0)); r.Batch.Quarantined != 2 || r.Batch.Accepted != 0 {
		t.Fatalf("v2 accepted before the revision was approved: %+v", r.Batch)
	}
	got := m(svc.ApproveSourceRevision(as(sourceApprover), prj.ID, src.ID, rev.ID))
	if got.ID != src.ID || got.SpecRevision != 1 || got.Spec.SchemaVersion != "v2" || !got.Approved {
		t.Fatalf("approved revision: %+v", got)
	}
	if vs := m(svc.ListSchemaVersions(alice, prj.ID, src.ID)); len(vs) != 2 || vs[1].Version != "v2" || vs[1].SpecRevision != 1 {
		t.Fatalf("schema versions after the revision: %+v", vs)
	}
	if n := len(m(svc.ListCheckpoints(alice, prj.ID, src.ID))); n < cps {
		t.Fatalf("checkpoints lost by the revision: %d -> %d", cps, n)
	}
	// The quarantined v2 records are reprocessed with the approved version.
	rp := m(svc.ReprocessQuarantine(alice, prj.ID, src.ID, service.ReprocessRequest{}))
	if rp.Reprocessed != 3 || rp.Batch.Accepted != 2 || rp.Batch.Quarantined != 0 || len(rp.ResolvedGap) != 2 {
		t.Fatalf("reprocess: %+v", rp)
	}
	if got := m(svc.GetSource(alice, prj.ID, src.ID)); got.State == domain.SrcQuarantined {
		t.Fatalf("source still QUARANTINED after reprocessing: %s", got.State)
	}
	// The older version is still accepted, the history is kept, an unknown version stays out.
	put(t, dir, "orders.jsonl", strings.Join(append(lines, `{"event_id":"E-3","id":"O-3","qty":"3","sv":"v3"}`), "\n")+"\n")
	r = m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r.Batch.Accepted != 0 || r.Batch.Quarantined != 1 || ledgerCount(t, svc, prj.ID, "shop") != 3 {
		t.Fatalf("after the revision: %+v, %d events", r.Batch, ledgerCount(t, svc, prj.ID, "shop"))
	}
	if n := len(m(svc.ListBatches(alice, prj.ID, src.ID))); n != 4 {
		t.Fatalf("batch history: %d batches, want 4", n)
	}
}

// quarantine-dead-letter-not-reprocessable: quarantined input is kept in a restricted raw
// buffer that only the raw-read permission (owner) can read, every read is audited, and the
// raw input expires with raw_days.
func TestQuarantineRawBufferIsRestrictedAndExpires(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "wms_reservations.jsonl", `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z","undeclared":"x"}
`)
	put(t, dir, "erp_order_lines.csv", s1ERP+"10484,1\n")
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "raw-buffer"}))
	if err := svc.AddMember(alice, prj.ID, "rita", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	erp := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	approveSrc(t, svc, alice, prj.ID, wms.ID)
	approveSrc(t, svc, alice, prj.ID, erp.ID)
	m(svc.Ingest(alice, prj.ID, wms.ID, 0))
	m(svc.Ingest(alice, prj.ID, erp.ID, 0))
	qs := m(svc.ListQuarantine(alice, prj.ID, wms.ID))
	if len(qs) != 1 || qs[0].RawRef == "" || qs[0].RawKind != "record" || qs[0].Reason != "undeclared_field" {
		t.Fatalf("quarantined record without a raw buffer entry: %+v", qs)
	}
	for _, who := range []string{sourceApprover, "rita"} {
		if _, err := svc.GetQuarantineRaw(as(who), prj.ID, wms.ID, qs[0].ID); code(err) != service.CodePolicyDenied {
			t.Fatalf("%s read restricted raw input: %v", who, err)
		}
	}
	raw := m(svc.GetQuarantineRaw(alice, prj.ID, wms.ID, qs[0].ID))
	if raw.Classification != "restricted" || !strings.Contains(string(raw.Record), `"undeclared":"x"`) {
		t.Fatalf("raw buffer entry: %+v", raw)
	}
	audited := false
	for _, e := range m(svc.Audit(alice, prj.ID, 0, 10000)) {
		audited = audited || (e.Action == "quarantine.raw.read" && e.Object == qs[0].ID && e.Actor == "alice")
	}
	if !audited {
		t.Fatal("raw read not audited")
	}
	rows := m(svc.ListQuarantine(alice, prj.ID, erp.ID))
	if len(rows) != 1 || rows[0].RawKind != "row" || rows[0].RawRef == "" {
		t.Fatalf("connector reject without its raw row: %+v", rows)
	}
	if _, err := svc.ReprocessQuarantine(alice, prj.ID, erp.ID, service.ReprocessRequest{}); code(err) != service.CodeInvalidInput {
		t.Fatalf("a raw row (not a record) must not be reprocessable: %v", err)
	}
	// raw_days (default 7) later the raw input is gone.
	svc.Now = func() time.Time { return fixed.Add(8 * 24 * time.Hour) }
	svc.PurgeExpired(as("system"))
	if _, err := svc.GetQuarantineRaw(alice, prj.ID, wms.ID, qs[0].ID); code(err) != service.CodeNotFound {
		t.Fatalf("expired raw input still readable: %v", err)
	}
}

// Admitted limit (reconcile event budget): the deployment maximum is discoverable in the
// capabilities; a project admin can lower the budget of a project (never above the maximum),
// and the reconciliation obeys it.
func TestReconcileEventBudgetIsConfigurablePerProject(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	caps := w.svc.Capabilities(context.Background())
	if caps.Limits.ReconcileEventBudgetMax != w.svc.Cfg.MaxEvents || caps.Limits.ReconcileEventBudget != w.svc.Cfg.MaxEvents {
		t.Fatalf("capabilities limits: %+v", caps.Limits)
	}
	if _, err := w.svc.SetProjectLimits(w.bob, w.project, domain.ProjectLimits{ReconcileEventBudget: 2}); code(err) != service.CodePolicyDenied {
		t.Fatalf("a reviewer changed the project limits: %v", err)
	}
	if _, err := w.svc.SetProjectLimits(w.alice, w.project, domain.ProjectLimits{ReconcileEventBudget: w.svc.Cfg.MaxEvents + 1}); code(err) != service.CodeInvalidInput {
		t.Fatalf("budget above the deployment maximum accepted: %v", err)
	}
	v := m(w.svc.SetProjectLimits(w.alice, w.project, domain.ProjectLimits{ReconcileEventBudget: 2}))
	if v.ReconcileEventBudget != 2 || v.ReconcileEventBudgetDefault {
		t.Fatalf("project limits: %+v", v)
	}
	job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules}, ""))
	if job.State == domain.JobSucceeded || !strings.Contains(job.Error, "event budget 2 exceeded") || !strings.Contains(job.Error, "reconcile_event_budget") {
		t.Fatalf("reconciliation over the project budget: %s %s", job.State, job.Error)
	}
	m(w.svc.SetProjectLimits(w.alice, w.project, domain.ProjectLimits{}))
	if got := m(w.svc.GetProjectLimits(w.alice, w.project)); got.ReconcileEventBudget != w.svc.Cfg.MaxEvents || !got.ReconcileEventBudgetDefault {
		t.Fatalf("limits after reset: %+v", got)
	}
	if job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules}, "")); job.State != domain.JobSucceeded {
		t.Fatalf("reconciliation within the default budget: %s %s", job.State, job.Error)
	}
}

// sql-discovery-not-preserved: a successful validation keeps the discovery as the source's
// profile (fields, entity types, read scopes) for later review.
func TestValidationKeepsSourceProfile(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "erp_order_lines.csv", s1ERP)
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "profile"}))
	src := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	if _, err := svc.GetSourceProfile(alice, prj.ID, src.ID); err == nil {
		t.Fatal("profile exists before any validation")
	}
	approveSrc(t, svc, alice, prj.ID, src.ID)
	d := m(svc.ValidateSource(alice, prj.ID, src.ID))
	p := m(svc.GetSourceProfile(alice, prj.ID, src.ID))
	if p.SpecHash != src.SpecHash || strings.Join(p.Fields, ",") != strings.Join(d.Fields, ",") || len(p.Fields) != 5 || strings.Join(p.EntityTypes, ",") != "order_line" ||
		len(p.ReadScopes) != 1 {
		t.Fatalf("profile %+v does not keep the discovery %+v", p, d)
	}
}
