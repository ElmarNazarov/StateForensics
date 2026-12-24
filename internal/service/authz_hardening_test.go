package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func principalOf(t *testing.T, svc *service.Service, tok string) context.Context {
	t.Helper()
	p, err := auth.Authenticate(context.Background(), svc.Store, tok)
	if err != nil {
		t.Fatal(err)
	}
	return auth.With(context.Background(), p)
}

// SF-FR-01 / SF-T-01: a global administrator issues tokens for service subjects and
// provisions the first token of a subject that belongs to no project; a token for a human
// project member is break-glass impersonation: reason required, at most 24 hours, reduced
// scopes, no evidence, export, approvals or further tokens, audited in the member's projects.
func TestAdminTokensForMembersAreBreakGlassImpersonation(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "impersonation"}))
	_, _, root := tokenCtx(t, svc, "root", []string{"admin"}, nil, time.Hour)

	if _, rec, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "svc:ci", Scopes: []string{"read"}}); err != nil || rec.Impersonation {
		t.Fatalf("service token: %+v %v", rec, err)
	}
	if _, rec, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "newcomer"}); err != nil || rec.Impersonation {
		t.Fatalf("provisioning a subject without memberships: %+v %v", rec, err)
	}
	reason := "incident INC-7: reproduce what alice sees"
	for name, tc := range map[string]struct {
		req  service.TokenRequest
		want string
	}{
		"no reason":    {service.TokenRequest{Subject: "alice"}, service.CodeInvalidInput},
		"short reason": {service.TokenRequest{Subject: "alice", Reason: "because"}, service.CodeInvalidInput},
		"over 24h":     {service.TokenRequest{Subject: "alice", Reason: reason, TTL: 48 * time.Hour}, service.CodeInvalidInput},
		"full TTL":     {service.TokenRequest{Subject: "alice", Reason: reason, TTL: 2160 * time.Hour}, service.CodeInvalidInput},
		"export scope": {service.TokenRequest{Subject: "alice", Reason: reason, Scopes: []string{"read", "export"}}, service.CodePolicyDenied},
		"admin scope":  {service.TokenRequest{Subject: "alice", Reason: reason, Scopes: []string{"admin"}}, service.CodePolicyDenied},
	} {
		if _, _, err := svc.IssueTokenFor(root, tc.req); code(err) != tc.want {
			t.Errorf("%s: %v, want %s", name, err, tc.want)
		}
	}
	tok, rec, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "alice", Reason: reason})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Impersonation || rec.Reason != reason || !slices.Equal(rec.Scopes, []string{"read"}) || time.Until(rec.ExpiresAt) > service.ImpersonationMaxTTL {
		t.Fatalf("impersonation token: %+v", rec)
	}
	imp := principalOf(t, svc, tok)
	if !auth.From(imp).Impersonated {
		t.Fatal("principal not marked impersonated")
	}
	m(svc.GetProject(imp, prj.ID))
	if _, _, err := svc.ListFindings(imp, prj.ID, service.FindingFilter{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("impersonation reads evidence: %v", err)
	}
	if _, err := svc.DetokenizeIdentifiers(imp, prj.ID, service.DetokenizeRequest{Tokens: []string{"idt_x"}}); code(err) != service.CodePolicyDenied {
		t.Fatalf("impersonation detokenizes: %v", err)
	}
	if _, _, err := svc.IssueTokenFor(imp, service.TokenRequest{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("impersonation mints a token: %v", err)
	}
	if _, _, err := svc.CreateSession(imp, service.SessionRequest{}); code(err) != service.CodePolicyDenied {
		t.Fatalf("impersonation opens a session: %v", err)
	}
	ev := auditActions(t, svc, alice, prj.ID)
	i := slices.IndexFunc(ev, func(e domain.AuditEvent) bool { return e.Action == "token.issue.impersonation" })
	if i < 0 || !strings.Contains(string(mustJSON(ev[i].Detail)), reason) {
		t.Fatalf("impersonation not in the member's project trail with its reason: %+v", ev)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

// SF-FR-01: a non-admin caller naming a source of a project it cannot read gets the same
// answer as for a source that does not exist (no existence oracle through token minting).
func TestTokenMintingDoesNotRevealOtherProjectsSources(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "private"}))
	erp := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	_, _, bob := tokenCtx(t, svc, "bob", nil, nil, time.Hour)
	_, _, errReal := svc.IssueTokenFor(bob, service.TokenRequest{Projects: []string{prj.ID}, Sources: []string{erp.ID}})
	_, _, errNone := svc.IssueTokenFor(bob, service.TokenRequest{Projects: []string{prj.ID}, Sources: []string{"src_nope"}})
	if code(errReal) != service.CodeInvalidInput || code(errNone) != service.CodeInvalidInput {
		t.Fatalf("existing foreign source: %v; missing source: %v", errReal, errNone)
	}
	if strings.ReplaceAll(service.AsError(errReal).Message, erp.ID, "X") != strings.ReplaceAll(service.AsError(errNone).Message, "src_nope", "X") {
		t.Fatalf("answers differ: %q vs %q", service.AsError(errReal).Message, service.AsError(errNone).Message)
	}
}

// SF-FR-02 / SF-T-02: field classifications are validated against the schema enum exactly
// (case-sensitive) and must name declared fields; an unknown class never fails open.
func TestValidateSpecRejectsUnknownClassifications(t *testing.T) {
	for name, tc := range map[string]struct {
		classes map[string]string
		bad     string
	}{
		"Secret":     {map[string]string{"status": "Secret"}, "fieldClassifications.status"},
		"PII":        {map[string]string{"status": "PII"}, "fieldClassifications.status"},
		"unknown":    {map[string]string{"qty": "confidential"}, "fieldClassifications.qty"},
		"undeclared": {map[string]string{"api_token": "secret"}, "fieldClassifications.api_token"},
	} {
		spec := erpSpec()
		spec.FieldClassifications = tc.classes
		if errs := service.ValidateSpec(spec); errs[tc.bad] == "" {
			t.Errorf("%s: accepted (%v)", name, errs)
		}
	}
	spec := erpSpec()
	spec.FieldClassifications = map[string]string{"status": "pii", "qty": "money", "line": "public", "order_no": "internal"}
	if errs := service.ValidateSpec(spec); len(errs) != 0 {
		t.Fatalf("valid classifications refused: %v", errs)
	}
}

// SF-FR-02 / SF-T-02: the scope is validated per adapter at registration, and the registry
// record carries the adapter version and capabilities.
func TestValidateSpecChecksScopePerAdapter(t *testing.T) {
	with := func(adapter string, scope domain.SourceScope) domain.SourceSpec {
		s := erpSpec()
		s.Adapter, s.Location = adapter, ""
		scope.EntityType = "order_line"
		s.Scope = scope
		return s
	}
	withLoc := func(s domain.SourceSpec, loc string) domain.SourceSpec { s.Location = loc; return s }
	for name, tc := range map[string]struct {
		spec domain.SourceSpec
		bad  string
	}{
		"postgres without tables": {with("postgres-snapshot-v1", domain.SourceScope{}), "scope.tables"},
		"postgres bad table":      {with("postgres-snapshot-v1", domain.SourceScope{Tables: []string{"orders; drop"}}), "scope.tables"},
		"csv with tables":         {with("csv-v1", domain.SourceScope{Tables: []string{"orders"}}), "scope.tables"},
		"kafka without topics":    {withLoc(with("kafka-v1", domain.SourceScope{}), "kafka://broker.example.test:9092"), "scope.topics"},
		"kafka with a queue":      {with("kafka-v1", domain.SourceScope{Topics: []string{"orders"}, Queue: "q"}), "scope.queue"},
		"rabbit without queue":    {with("rabbitmq-mirror-v1", domain.SourceScope{MirrorOf: "orders"}), "scope.queue"},
		"csv with mirrorOf":       {with("csv-v1", domain.SourceScope{MirrorOf: "orders"}), "scope.mirrorOf"},
		"rest with topics":        {with("rest-v1", domain.SourceScope{Topics: []string{"t"}}), "scope.topics"},
	} {
		if errs := service.ValidateSpec(tc.spec); errs[tc.bad] == "" {
			t.Errorf("%s: accepted (%v)", name, errs)
		}
	}
	for name, spec := range map[string]domain.SourceSpec{
		"postgres": with("postgres-snapshot-v1", domain.SourceScope{Tables: []string{"public.orders"}}),
		"kafka":    with("kafka-v1", domain.SourceScope{Topics: []string{"orders"}}),
		"rabbit":   with("rabbitmq-mirror-v1", domain.SourceScope{Queue: "orders-copy", MirrorOf: "orders"}),
		"odata":    with("odata-v4", domain.SourceScope{EntitySets: []string{"Orders"}}),
	} {
		if errs := service.ValidateSpec(spec); len(errs) != 0 {
			t.Errorf("%s refused: %v", name, errs)
		}
	}
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "registry"}))
	src := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	if src.AdapterVersion != "csv-v1@"+service.Version || len(src.Capabilities) == 0 || src.SpecHash == "" || src.State == "" || src.Completeness == "" {
		t.Fatalf("registry record: version=%q caps=%v hash=%q state=%q completeness=%q", src.AdapterVersion, src.Capabilities, src.SpecHash, src.State, src.Completeness)
	}
}

// SF-FR-01 / SF-NFR-14: a source-restricted (connector) token reads only its own sources'
// profile, schema versions and revisions; another source's look like missing ones.
func TestSourceRestrictedTokenCannotReadOtherSourcesMetadata(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "connector"}))
	erp := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	wms := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	if err := svc.Store.Put(context.Background(), storage.KSourceProfile, prj.ID, wms.ID, domain.SourceProfile{Fields: []string{"reserved_qty"}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.AddMember(alice, prj.ID, "svc:erp-connector", domain.RoleService); err != nil {
		t.Fatal(err)
	}
	_, _, root := tokenCtx(t, svc, "root", []string{"admin"}, nil, time.Hour)
	tok, _, err := svc.IssueTokenFor(root, service.TokenRequest{Subject: "svc:erp-connector", Scopes: []string{"read", "ingest"}, Projects: []string{prj.ID}, Sources: []string{erp.ID}})
	if err != nil {
		t.Fatal(err)
	}
	conn := principalOf(t, svc, tok)
	if _, err := svc.GetSourceProfile(conn, prj.ID, wms.ID); code(err) != service.CodeNotFound {
		t.Fatalf("connector reads another source's profile: %v", err)
	}
	if _, err := svc.ListSchemaVersions(conn, prj.ID, wms.ID); code(err) != service.CodeNotFound {
		t.Fatalf("connector reads another source's schema versions: %v", err)
	}
	if _, err := svc.ListSourceRevisions(conn, prj.ID, wms.ID); code(err) != service.CodeNotFound {
		t.Fatalf("connector reads another source's revisions: %v", err)
	}
	m(svc.ListSchemaVersions(conn, prj.ID, erp.ID))
	m(svc.ListSourceRevisions(conn, prj.ID, erp.ID))
	m(svc.GetSourceProfile(alice, prj.ID, wms.ID))
}

// SF-FR-01: reconciliation summaries and matching counts are evidence: a project member
// without evidence.read (an operator) sees the run, not its result counts.
func TestReconciliationSummariesNeedEvidenceRead(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "summaries"}))
	if err := svc.AddMember(alice, prj.ID, "olga", domain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	rec := domain.Reconciliation{ID: "rec_1", ProjectID: prj.ID, State: "succeeded", Summary: json.RawMessage(`{"CONFIRMED_MISMATCH":2}`), Matching: json.RawMessage(`{"matched":5}`)}
	if err := svc.Store.Put(context.Background(), storage.KReconciliation, prj.ID, rec.ID, rec); err != nil {
		t.Fatal(err)
	}
	olga := as("olga")
	if r := m(svc.GetReconciliation(olga, prj.ID, rec.ID)); r.Summary != nil || r.Matching != nil || r.State != "succeeded" {
		t.Fatalf("operator get: %+v", r)
	}
	if rs := m(svc.ListReconciliations(olga, prj.ID)); len(rs) != 1 || rs[0].Summary != nil || rs[0].Matching != nil {
		t.Fatalf("operator list: %+v", rs)
	}
	if cov := m(svc.Coverage(olga, prj.ID, rec.ID)); cov["summary"] != nil && len(cov["summary"].(json.RawMessage)) > 0 {
		t.Fatalf("operator coverage summary: %v", cov["summary"])
	}
	if r := m(svc.GetReconciliation(alice, prj.ID, rec.ID)); r.Summary == nil || r.Matching == nil {
		t.Fatalf("owner lost the summary: %+v", r)
	}
}

// SF-NFR-15 / §17.3: project retention is refused outside the declared bounds, an omitted
// value takes the default, and a legal hold needs a reason; its authority is the caller and
// it is audited.
func TestProjectRetentionBoundsAndLegalHold(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	for name, r := range map[string]domain.Retention{
		"audit 1 day":         {AuditDays: 1},
		"raw for centuries":   {RawDays: 100000},
		"sanitized too long":  {SanitizedDays: 5000},
		"negative":            {SanitizedDays: -1},
		"hold without reason": {LegalHold: true},
	} {
		if _, err := svc.CreateProject(alice, service.CreateProject{Name: "x", Retention: &r}); code(err) != service.CodeInvalidInput {
			t.Errorf("%s: %v", name, err)
		}
	}
	p := m(svc.CreateProject(alice, service.CreateProject{Name: "partial", Retention: &domain.Retention{AuditDays: 120}}))
	if p.Retention.AuditDays != 120 || p.Retention.SanitizedDays != 30 || p.Retention.RawDays != 7 {
		t.Fatalf("partial retention: %+v", p.Retention)
	}
	reason := "litigation hold LH-2026-04 requested by counsel"
	held := m(svc.CreateProject(alice, service.CreateProject{Name: "held", Retention: &domain.Retention{LegalHold: true, LegalHoldReason: reason, LegalHoldBy: "mallory"}}))
	if !held.Retention.LegalHold || held.Retention.LegalHoldBy != "alice" || held.Retention.LegalHoldAt == nil || held.Retention.LegalHoldReason != reason {
		t.Fatalf("legal hold: %+v", held.Retention)
	}
	if !hasAction(auditActions(t, svc, alice, held.ID), "retention.legal_hold") {
		t.Fatal("legal hold not audited")
	}
}

// failingJobs fails the creation of job records while armed.
type failingJobs struct {
	storage.Store
	armed atomic.Bool
}

func (f *failingJobs) Create(ctx context.Context, kind, project, id string, v any) error {
	if kind == storage.KJob && f.armed.Load() {
		return errors.New("store unavailable")
	}
	return f.Store.Create(ctx, kind, project, id, v)
}

// §17.1: an idempotency claim is released when the job creation fails, so a retry with the
// same key creates the job instead of failing on a job that never existed.
func TestIdempotencyClaimReleasedWhenJobCreationFails(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	fs := &failingJobs{Store: st}
	svc := service.New(fs, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir})
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "idem"}))
	putRuleSet(t, svc, prj.ID, "rs_ok", "approved")
	req := service.ReconcileRequest{RuleSetID: "rs_ok"}
	fs.armed.Store(true)
	if _, err := svc.StartReconciliation(alice, prj.ID, req, "key-1"); err == nil {
		t.Fatal("job creation should have failed")
	}
	fs.armed.Store(false)
	job, err := svc.StartReconciliation(alice, prj.ID, req, "key-1")
	if err != nil || job.ID == "" {
		t.Fatalf("retry with the same key: %+v %v", job, err)
	}
	again := m(svc.StartReconciliation(alice, prj.ID, req, "key-1"))
	if again.ID != job.ID {
		t.Fatalf("same key gave another job: %s vs %s", again.ID, job.ID)
	}
}

// §3 / §17.1: the text of a source's last error (driver errors carry hosts, users, values)
// is shown to evidence readers only; an operator gets the stable code and correlation ref.
func TestSourceErrorTextOnlyForEvidenceReaders(t *testing.T) {
	svc, _ := newLiteSvc(t)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "errors"}))
	src := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	if err := svc.AddMember(alice, prj.ID, "olga", domain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	raw := "pq: password authentication failed for user \"erp_reader\" at db-7.corp.example.test"
	var cur domain.Source
	if err := svc.Store.Update(context.Background(), storage.KSource, prj.ID, src.ID, &cur, func() error {
		cur.LastError, cur.LastErrorCode, cur.LastErrorRef = raw, "auth", "4bf92f3577b34da6a3ce929d0e0e4736"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	olga := as("olga")
	got := m(svc.GetSource(olga, prj.ID, src.ID))
	if strings.Contains(got.LastError, "erp_reader") || strings.Contains(got.LastError, "corp.example") || !strings.Contains(got.LastError, "auth") || !strings.Contains(got.LastError, cur.LastErrorRef) {
		t.Fatalf("operator sees %q", got.LastError)
	}
	if ls := m(svc.ListSources(olga, prj.ID)); strings.Contains(ls[0].LastError, "erp_reader") {
		t.Fatalf("operator list sees %q", ls[0].LastError)
	}
	health := m(svc.ConnectorHealth(olga, prj.ID))
	if len(health) != 1 || strings.Contains(health[0]["last_error"].(string), "erp_reader") || health[0]["last_error_code"] != "auth" {
		t.Fatalf("operator connector health: %v", health)
	}
	if full := m(svc.GetSource(alice, prj.ID, src.ID)); full.LastError != raw {
		t.Fatalf("owner sees %q", full.LastError)
	}
}
