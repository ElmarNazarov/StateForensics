package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

var sourceIDRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

var fieldTypes = map[string]bool{"string": true, "id": true, "decimal": true, "integer": true, "bool": true, "timestamp": true, "date": true}

// collectionTypes read a JSON array of scalars: list keeps order, set does not (§8.2).
var collectionTypes = map[string]bool{"list": true, "set": true}

// ValidateSpec performs static checks of a SourceSpec v1 (no I/O).
func ValidateSpec(spec domain.SourceSpec) map[string]string {
	errs := map[string]string{}
	if !sourceIDRe.MatchString(spec.SourceID) {
		errs["sourceId"] = "must match ^[a-z][a-z0-9_-]{0,62}$"
	}
	if _, ok := sources.SupportedAdapters[spec.Adapter]; !ok {
		errs["adapter"] = "unsupported adapter"
	}
	if spec.SchemaVersion == "" {
		errs["schemaVersion"] = "required"
	}
	if len(spec.Keys) == 0 {
		errs["keys"] = "at least one entity type key is required"
	}
	for et, k := range spec.Keys {
		if len(k) == 0 {
			errs["keys."+et] = "key fields required"
		}
		for _, f := range k {
			if _, ok := spec.Fields[f]; !ok {
				errs["keys."+et] = fmt.Sprintf("key field %q is not declared in fields", f)
			}
		}
	}
	if len(spec.Fields) == 0 {
		errs["fields"] = "declare every field with a type (undeclared fields are quarantined)"
	}
	for name, f := range spec.Fields {
		switch {
		case collectionTypes[f.Type]:
			if f.Items == nil || !fieldTypes[f.Items.Type] {
				errs["fields."+name] = f.Type + " needs items with a scalar type"
			}
		case !fieldTypes[f.Type]:
			errs["fields."+name] = "unknown type " + f.Type
		case f.Items != nil:
			errs["fields."+name] = "items applies to list and set fields only"
		}
	}
	for et, k := range spec.Keys {
		for _, f := range k {
			if collectionTypes[spec.Fields[f].Type] {
				errs["keys."+et] = fmt.Sprintf("key field %q is a %s; key fields must be scalar", f, spec.Fields[f].Type)
			}
		}
	}
	if spec.SecretRef != "" && !strings.HasPrefix(spec.SecretRef, "env://") && !strings.HasPrefix(spec.SecretRef, "file://") && !strings.HasPrefix(spec.SecretRef, "vault://") {
		errs["secretRef"] = "must be a reference (env://, file://, vault://), never an inline secret"
	}
	if p := sources.SecretRefProblemFor(spec.Project, spec.SecretRef); p != "" && errs["secretRef"] == "" {
		// Names the current form: env://SF_SECRET_<PROJECT>__<NAME> of this project, or file://
		// in the project's secrets directory.
		errs["secretRef"] = p
	} else if name, ok := strings.CutPrefix(spec.SecretRef, "env://"); ok && spec.Project != "" && !sources.ValidProjectSecretEnvName(spec.Project, name) {
		errs["secretRef"] = "env:// references in this project must name a " + sources.ProjectSecretEnvPrefix(spec.Project) + "* variable; another project's secret is never usable"
	}
	if strings.Contains(spec.Location, "@") && strings.Contains(spec.Location, "://") {
		errs["location"] = "credentials must not be embedded in location; use secretRef"
	} else if p := credentialQueryParam(spec.Location); p != "" {
		// The location is stored, echoed in gaps, errors and connector health: a token in its
		// query string would leak there (adapters.md rule 2).
		errs["location"] = fmt.Sprintf("query parameter %q looks like a credential; use secretRef", p)
	}
	switch spec.Time.DSTPolicy {
	case "", "reject", "earliest", "latest":
	default:
		errs["time.dstPolicy"] = "reject|earliest|latest"
	}
	if spec.Time.AllowedLateSeconds < 0 {
		errs["time.allowedLateSeconds"] = "must be >= 0"
	}
	if p := sources.DeltaProblem(spec); p != "" {
		errs["delta"] = p
	}
	if spec.Adapter == "rabbitmq-mirror-v1" {
		if p := sources.RabbitScopeProblem(spec); p != "" {
			errs["scope"] = p
		}
	}
	validateClassifications(spec, errs)
	validateAdapterScope(spec, errs)
	validateEntityTypesAndFormat(spec, errs)
	if t := spec.Transform; t != nil && (!transformPluginRe.MatchString(t.Plugin) || !transformDigestRe.MatchString(t.Digest)) {
		errs["transform"] = "transform needs plugin <name>@<version> and its pinned digest sha256:<64 hex>"
	}
	return errs
}

// AdapterVersion is the version recorded in a source's registry record: the certified
// adapter id and the build of the connector implementation that reads it ("csv-v1@0.9.0").
func AdapterVersion(adapter string) string { return adapter + "@" + Version }

// fieldClasses is the fieldClassifications enum of source-spec.v1.schema.json. Values are
// matched exactly (case-sensitive): an unknown class such as "Secret" or "PII" would
// otherwise fail open and export the field in clear text.
var fieldClasses = map[string]bool{"public": true, "internal": true, "pii": true, "secret": true, "money": true}

// validateClassifications checks fieldClassifications against the schema enum and the
// declared fields.
func validateClassifications(spec domain.SourceSpec, errs map[string]string) {
	names := make([]string, 0, len(spec.FieldClassifications))
	for f := range spec.FieldClassifications {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		c := spec.FieldClassifications[f]
		switch {
		case !fieldClasses[c]:
			errs["fieldClassifications."+f] = fmt.Sprintf("unknown classification %q: public|internal|pii|secret|money (lower case)", c)
		case len(spec.Fields) > 0:
			if _, ok := spec.Fields[f]; !ok {
				errs["fieldClassifications."+f] = fmt.Sprintf("field %q is not declared in fields", f)
			}
		}
	}
}

// adapterScopeKinds lists, per adapter, the scope kinds it reads and whether one is required.
// A scope kind the adapter does not read is refused at registration instead of being ignored.
var adapterScopeKinds = map[string]struct {
	allowed  []string
	required string
}{
	"csv-v1": {}, "json-v1": {}, "jsonl-v1": {}, "otlp-json-v1": {}, "webhook-v1": {},
	"xlsx-v1":              {allowed: []string{"tables"}},
	"postgres-snapshot-v1": {allowed: []string{"tables"}, required: "tables"},
	"mysql-snapshot-v1":    {allowed: []string{"tables"}, required: "tables"},
	"rest-v1":              {allowed: []string{"entitySets"}},
	"odata-v4":             {allowed: []string{"entitySets"}},
	"odata-v3":             {allowed: []string{"entitySets"}},
	"debezium-postgres-v1": {allowed: []string{"topics", "consumerGroup"}, required: "topics"},
	"debezium-mysql-v1":    {allowed: []string{"topics", "consumerGroup"}, required: "topics"},
	"kafka-v1":             {allowed: []string{"topics", "consumerGroup"}, required: "topics"},
	"rabbitmq-mirror-v1":   {allowed: []string{"queue", "mirrorOf"}, required: "queue"},
}

var sqlTableRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}(\.[A-Za-z_][A-Za-z0-9_]{0,62})?$`)

// validateAdapterScope checks the scope against what the adapter reads (registration-time
// checks of the rules the connectors enforce when they open).
func validateAdapterScope(spec domain.SourceSpec, errs map[string]string) {
	rule, ok := adapterScopeKinds[spec.Adapter]
	if !ok {
		return
	}
	present := map[string]bool{"tables": len(spec.Scope.Tables) > 0, "entitySets": len(spec.Scope.EntitySets) > 0, "topics": len(spec.Scope.Topics) > 0,
		"queue": spec.Scope.Queue != "", "consumerGroup": spec.Scope.ConsumerGroup != "", "mirrorOf": spec.Scope.MirrorOf != ""}
	for _, kind := range []string{"tables", "entitySets", "topics", "queue", "consumerGroup", "mirrorOf"} {
		if present[kind] && !slices.Contains(rule.allowed, kind) {
			errs["scope."+kind] = fmt.Sprintf("adapter %s does not read scope.%s", spec.Adapter, kind)
		}
	}
	required := rule.required
	if required == "topics" && !strings.HasPrefix(spec.Location, "kafka://") {
		required = "" // a recorded export file (local fixture mode) lists its own topics
	}
	if required != "" && !present[required] {
		errs["scope."+required] = fmt.Sprintf("adapter %s needs scope.%s", spec.Adapter, required)
	}
	switch spec.Adapter {
	case "postgres-snapshot-v1", "mysql-snapshot-v1":
		for _, t := range spec.Scope.Tables {
			if !sqlTableRe.MatchString(t) {
				errs["scope.tables"] = fmt.Sprintf("invalid table identifier %q", t)
			}
		}
	}
}

var (
	transformPluginRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}@[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]{1,32})?$`)
	transformDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

var credentialParamParts = []string{"token", "secret", "password", "passwd", "signature", "apikey", "api_key", "access_key", "credential", "authorization"}

// credentialQueryParam returns the first query parameter of a URL location whose name looks
// like a credential (token, key, secret, signature, password), or "".
func credentialQueryParam(location string) string {
	if !strings.Contains(location, "://") {
		return ""
	}
	u, err := url.Parse(location)
	if err != nil {
		return ""
	}
	for name := range u.Query() {
		n := strings.ReplaceAll(strings.ToLower(strings.TrimLeft(name, "$")), "-", "_")
		switch {
		case n == "key" || n == "sig" || n == "auth" || n == "pwd" || n == "pass" || strings.HasSuffix(n, "_key") || strings.HasSuffix(n, "_sig"):
			return name
		}
		for _, part := range credentialParamParts {
			if strings.Contains(n, part) {
				return name
			}
		}
	}
	return ""
}

func (s *Service) CreateSource(ctx context.Context, project string, spec domain.SourceSpec) (domain.Source, error) {
	p, err := s.authorize(ctx, project, auth.SourceWrite)
	if err != nil {
		return domain.Source{}, err
	}
	spec.Project = project
	if errs := ValidateSpec(spec); len(errs) > 0 {
		return domain.Source{}, &Error{Code: CodeInvalidInput, Status: 400, Message: "invalid source spec", Fields: errs}
	}
	var existing []domain.Source
	_ = listAll(ctx, s.Store, storage.KSource, project, nil, &existing)
	for _, e := range existing {
		if e.Spec.SourceID == spec.SourceID {
			return domain.Source{}, Conflict("source %q already exists", spec.SourceID)
		}
	}
	src := domain.Source{ID: domain.NewID("src"), ProjectID: project, Spec: spec, State: domain.SrcCreated, Capabilities: sources.SupportedAdapters[spec.Adapter],
		AdapterVersion: AdapterVersion(spec.Adapter), SpecHash: hashJSON(spec), CreatedAt: s.Now(), UpdatedAt: s.Now(), Completeness: "unknown", CreatedBy: p.Subject}
	if err := s.Store.Create(ctx, storage.KSource, project, src.ID, src); err != nil {
		return domain.Source{}, err
	}
	s.audit(ctx, project, "source.create", src.ID, map[string]string{"source": spec.SourceID, "adapter": spec.Adapter, "spec_hash": src.SpecHash})
	return src, nil
}

// GetSource returns a source. The text of its last error (driver and HTTP errors can carry
// host names, user names or value fragments) is shown to evidence readers only; other
// callers (operators, connector tokens) get its stable code and correlation reference.
func (s *Service) GetSource(ctx context.Context, project, id string) (domain.Source, error) {
	p, err := s.authorize(ctx, project, auth.ProjectRead)
	if err != nil {
		return domain.Source{}, err
	}
	if !sourceAllowed(ctx, id) {
		return domain.Source{}, storage.ErrNotFound
	}
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, id, &src); err != nil {
		return src, err
	}
	if s.Authz.Authorize(ctx, p, project, auth.EvidenceRead) != nil {
		src.LastError = sanitizedSourceError(src)
	}
	return src, nil
}

// ListSources lists the sources the caller may see, under the GetSource error rules.
func (s *Service) ListSources(ctx context.Context, project string) ([]domain.Source, error) {
	p, err := s.authorize(ctx, project, auth.ProjectRead)
	if err != nil {
		return nil, err
	}
	out := []domain.Source{}
	err = listAll(ctx, s.Store, storage.KSource, project, nil, &out)
	out = slices.DeleteFunc(out, func(x domain.Source) bool { return !sourceAllowed(ctx, x.ID) })
	if s.Authz.Authorize(ctx, p, project, auth.EvidenceRead) != nil {
		for i := range out {
			out[i].LastError = sanitizedSourceError(out[i])
		}
	}
	return out, err
}

// sanitizedSourceError is the last error of a source as shown to callers that are not
// evidence readers: its stable code and the correlation reference of the server log entry
// that holds the full text, never the driver's message.
func sanitizedSourceError(src domain.Source) string {
	if src.LastError == "" {
		return ""
	}
	code := src.LastErrorCode
	if code == "" {
		code = "source_error"
	}
	if src.LastErrorRef == "" {
		return code
	}
	return code + " (details in the server log, correlation " + src.LastErrorRef + ")"
}

// sourceErrorRef logs a source failure with its full text and returns the correlation
// reference stored with it (the request's trace id, else its request id, else a new id).
func (s *Service) sourceErrorRef(ctx context.Context, project, id, msg string) string {
	ref := telemetry.TraceID(ctx)
	if ref == "" {
		ref = RequestID(ctx)
	}
	if ref == "" {
		ref = domain.NewID("err")
	}
	slog.WarnContext(ctx, "source error", "project", project, "source", id, "correlation_ref", ref, "error", msg)
	return ref
}

func (s *Service) sourceByName(ctx context.Context, project, name string) (domain.Source, error) {
	var all []domain.Source
	if err := listAll(ctx, s.Store, storage.KSource, project, nil, &all); err != nil {
		return domain.Source{}, err
	}
	for _, x := range all {
		if x.Spec.SourceID == name || x.ID == name {
			return x, nil
		}
	}
	return domain.Source{}, storage.ErrNotFound
}

// ApproveSource records the source owner's approval of the declared read scopes. Approval is
// four-eyes: the member who registered the source cannot approve it, unless the deployment
// allows self-approval (local personal mode), which is audited as self-approved. The
// approved spec's schema version becomes the source's first approved schema version.
func (s *Service) ApproveSource(ctx context.Context, project, id string) (domain.Source, error) {
	p, err := s.authorize(ctx, project, auth.SourceApprove)
	if err != nil {
		return domain.Source{}, err
	}
	selfOK, _, err := s.selfApproval(ctx, project)
	if err != nil {
		return domain.Source{}, err
	}
	var src domain.Source
	self := false
	err = s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		if src.Revoked {
			return Denied("source is revoked")
		}
		self = false
		if src.CreatedBy != "" && src.CreatedBy == p.Subject {
			if !selfOK {
				return Denied("source approval must come from a member other than its registrant")
			}
			self = true
		}
		src.Approved, src.ApprovedBy, src.UpdatedAt = true, p.Subject, s.Now()
		return nil
	})
	if err == nil {
		if err = s.recordSchemaVersion(ctx, project, src, src.Spec, src.SpecRevision, src.CreatedBy, p.Subject); err != nil {
			return src, err
		}
		s.audit(ctx, project, "source.approve", id, map[string]any{"spec_hash": src.SpecHash, "self_approved": self})
	}
	return src, err
}

func (s *Service) RevokeSource(ctx context.Context, project, id string) (domain.Source, error) {
	if _, err := s.authorize(ctx, project, auth.SourceApprove); err != nil {
		return domain.Source{}, err
	}
	var src domain.Source
	from := ""
	err := s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		from = src.State
		src.Revoked, src.Approved, src.State, src.UpdatedAt = true, false, domain.SrcStopped, s.Now()
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "source.revoke", id, nil)
		s.auditSourceState(ctx, project, id, from, domain.SrcStopped, map[string]any{"reason": "revoked"})
		// Revoking a source revokes its credentials: schedules reading it are suspended.
		s.suspendSchedulesForSource(ctx, project, src.Spec.SourceID, reasonSourceRevoked)
	}
	return src, err
}

func (s *Service) SetSourceState(ctx context.Context, project, id, state string) (domain.Source, error) {
	if _, err := s.authorize(ctx, project, auth.SourceIngest); err != nil {
		return domain.Source{}, err
	}
	allowed := map[string]bool{domain.SrcPaused: true, domain.SrcStopped: true, domain.SrcStreaming: true}
	if !allowed[state] {
		return domain.Source{}, Invalid("state must be PAUSED, STOPPED or STREAMING")
	}
	if !sourceAllowed(ctx, id) {
		return domain.Source{}, storage.ErrNotFound
	}
	var src domain.Source
	from, to := "", state
	err := s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		if state == domain.SrcStreaming && (!src.Approved || src.Revoked) {
			return &Error{Code: CodeApprovalRequired, Status: 403, Message: "source owner approval required"}
		}
		from, to = src.State, state
		// A stop requested while a snapshot is read ends the read first (STOPPING); the
		// ingest run moves the source to STOPPED after the page in progress.
		if state == domain.SrcStopped && from == domain.SrcSnapshotting {
			to = domain.SrcStopping
		}
		if !domain.CanTransitionSource(from, to) {
			return Conflict("source lifecycle: %s -> %s is not allowed", from, to)
		}
		src.State, src.UpdatedAt = to, s.Now()
		return nil
	})
	if err == nil {
		s.auditSourceState(ctx, project, id, from, to, map[string]any{"requested": state})
	}
	return src, err
}

// ValidateSource connects read-only, discovers fields/partitions and checks privileges.
// Before the source owner approves the read scopes it performs only the static checks: no
// connection, no sample read, no field discovery (approval is required before reading).
func (s *Service) ValidateSource(ctx context.Context, project, id string) (sources.Discovery, error) {
	if _, err := s.authorize(ctx, project, auth.SourceWrite); err != nil {
		return sources.Discovery{}, err
	}
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, id, &src); err != nil {
		return sources.Discovery{}, err
	}
	if !src.Approved || src.Revoked {
		ets := make([]string, 0, len(src.Spec.Keys))
		for et := range src.Spec.Keys {
			ets = append(ets, et)
		}
		sort.Strings(ets)
		s.audit(ctx, project, "source.validate", id, map[string]any{"ok": true, "static_only": true})
		return sources.Discovery{Capabilities: src.Capabilities, EntityTypes: ets, Fields: []string{}, PIIPreview: map[string]string{},
			Warnings: []string{"static checks only: connectivity and field discovery read the source and run after source-owner approval"}}, nil
	}
	prev := s.beginValidation(ctx, project, id)
	c, err := sources.Open(src.Spec, s.sourceEnv(project))
	var d sources.Discovery
	if err == nil {
		d, err = c.Discover(ctx)
		c.Close()
	}
	s.endValidation(context.WithoutCancel(ctx), project, id, prev, err)
	s.audit(ctx, project, "source.validate", id, map[string]any{"ok": err == nil})
	if err != nil {
		return d, Invalid("validation failed: %v", err)
	}
	if err := s.saveSourceProfile(ctx, project, src, d); err != nil {
		return d, err
	}
	// Undeclared discovered fields are listed as warnings: they would be quarantined.
	declared := map[string]bool{}
	for f, fd := range src.Spec.Fields {
		declared[f] = true
		if fd.Source != "" {
			declared[fd.Source] = true
		}
	}
	for _, f := range []string{src.Spec.EventID.Field, src.Spec.EventID.OffsetField, src.Spec.EventID.PartitionField, src.Spec.EventID.OpField, src.Spec.EventID.CausationField,
		src.Spec.EventID.CorrelationField, src.Spec.EventID.TraceField, src.Spec.EventID.SpanField, src.Spec.EventID.ParentSpanField, src.Spec.EventID.TransactionField, src.Spec.Time.EventTimeField} {
		declared[f] = true
	}
	for _, f := range d.Fields {
		if !declared[f] {
			d.Warnings = append(d.Warnings, fmt.Sprintf("field %q is not declared; records containing it will be quarantined", f))
		}
	}
	return d, nil
}

// recordSchema builds the engine RecordSchema for one entity type of a source.
func recordSchema(spec domain.SourceSpec, entityType string) map[string]any {
	fields := map[string]any{}
	for name, f := range spec.Fields {
		fs := map[string]any{"type": f.Type}
		if f.Unit != "" {
			fs["unit"] = f.Unit
		}
		if f.Scale != nil {
			fs["scale"] = *f.Scale
		}
		if f.Source != "" {
			fs["source"] = f.Source
		}
		if len(f.NullTokens) > 0 {
			fs["nullTokens"] = f.NullTokens
		}
		if it := f.Items; it != nil {
			item := map[string]any{"type": it.Type}
			if it.Unit != "" {
				item["unit"] = it.Unit
			}
			if it.Scale != nil {
				item["scale"] = *it.Scale
			}
			if len(it.NullTokens) > 0 {
				item["nullTokens"] = it.NullTokens
			}
			fs["items"] = item
		}
		fields[name] = fs
	}
	zone := spec.Time.ObservedZone
	if zone == "" {
		zone = "UTC"
	}
	dst := spec.Time.DSTPolicy
	if dst == "" {
		dst = "reject"
	}
	return map[string]any{"entity_type": entityType, "key": spec.Keys[entityType], "fields": fields, "known_schema_versions": []string{spec.SchemaVersion},
		"policy": map[string]any{"zone": zone, "dst": dst}, "clock_uncertainty_ms": spec.Time.ClockUncertaintyMs}
}

type normalizeOut struct {
	Events         []json.RawMessage    `json:"events"`
	ContentDigests []string             `json:"content_digests"`
	Indexes        []int                `json:"indexes"`
	Quarantined    [][2]json.RawMessage `json:"quarantined"`
	Duplicates     int                  `json:"duplicates"`
	InputDigest    string               `json:"input_digest"`
}

type eventHead struct {
	EventID      string  `json:"event_id"`
	SourceKey    *string `json:"source_key"`
	SourceKeyRef string  `json:"source_key_ref"`
	Source       string  `json:"source"`
	Partition    string  `json:"partition"`
	Offset       *string `json:"offset"`
	EntityType   string  `json:"entity_type"`
	ObservedTime string  `json:"observed_time"`
	EventTime    *string `json:"event_time"`
	Digest       string  `json:"digest"`
}

type IngestResult struct {
	Batch        domain.IngestBatch `json:"batch"`
	Gaps         []domain.Gap       `json:"gaps"`
	Pages        int                `json:"pages"`
	Completeness string             `json:"completeness"`
}

// Ingest pulls a snapshot (or the next stream pages) from an approved source and appends
// canonical events to the ledger. Checkpoints advance only after the durable append (§8.1);
// rejected records are quarantined by digest and never silently dropped.
func (s *Service) Ingest(ctx context.Context, project, id string, maxPages int) (IngestResult, error) {
	if _, err := s.authorize(ctx, project, auth.SourceIngest); err != nil {
		return IngestResult{}, err
	}
	if !sourceAllowed(ctx, id) {
		return IngestResult{}, storage.ErrNotFound
	}
	return s.ingest(ctx, project, id, maxPages)
}

// ingest is Ingest after authorization (read-only towards the source; appends to the ledger).
func (s *Service) ingest(ctx context.Context, project, id string, maxPages int) (res IngestResult, err error) {
	defer func() { s.observeIngest(project, id, res, err) }()
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, id, &src); err != nil {
		return IngestResult{}, err
	}
	if !src.Approved || src.Revoked {
		return IngestResult{}, &Error{Code: CodeApprovalRequired, Status: 403, Message: "source owner approval required before reading"}
	}
	if src.State == domain.SrcPaused || src.State == domain.SrcStopped || src.State == domain.SrcStopping {
		return IngestResult{}, Conflict("source is %s", src.State)
	}
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		return IngestResult{}, err
	}
	// Project ingest quotas: a read that would start over a quota is refused before anything
	// is read, and the source keeps an open quota gap (never complete by omission).
	quota, err := s.loadQuotaState(ctx, project)
	if err != nil {
		return IngestResult{}, err
	}
	if q := quota.reached(0, 0); q != "" {
		return IngestResult{}, s.refuseRead(ctx, project, src, quota, q)
	}
	// A streaming source stays STREAMING whatever one run finds: the connector daemon keeps
	// polling it, a failed run is recorded as last error with unknown completeness and a
	// quarantined record as an open gap, and the next good read recovers. A snapshot source
	// whose read fails is FAILED until it is read again.
	streaming := IsStreamingAdapter(src.Spec.Adapter) || src.State == domain.SrcStreaming
	failState := domain.SrcFailed
	if streaming {
		failState = domain.SrcStreaming
	}
	readStart := s.Now()
	conn, err := sources.Open(src.Spec, s.sourceEnv(project))
	if err != nil {
		s.failRead(ctx, project, src, failState, err, readStart)
		return IngestResult{}, Invalid("open source: %v", err)
	}
	defer conn.Close()
	s.markSource(ctx, project, id, domain.SrcSnapshotting, "", "", "")
	// A read that does not finish leaves the source in an unknown state: the previous
	// completeness described data this run may have partly replaced (§8.3). A read that failed
	// for an infrastructure reason (network, authentication, timeout) is recorded as such.
	defer func() {
		if err != nil {
			s.failRead(context.WithoutCancel(ctx), project, src, failState, err, readStart)
		}
	}()

	cursor, seqs, err := s.loadCursor(ctx, project, id)
	if err != nil {
		return IngestResult{}, err
	}
	batch := domain.IngestBatch{ID: domain.NewID("bat"), SourceID: id, Method: "", CreatedAt: s.Now(), Boundary: map[string]string{}}
	if maxPages <= 0 {
		maxPages = 1_000_000
	}
	completeness, watermark := "", ""
	reachedDone, fresh := false, false
	partWM := map[string]string{} // stream partitions: read-start bound when caught up, else ""
	snapshotState := src.SnapshotState
	digests := []string{}
	// Entity keys seen by this run, for snapshot absence (a full complete snapshot read).
	seen := map[string]bool{}
	var dd *snapshotDedup
	if isSQLSnapshot(src.Spec) {
		if dd, err = s.newSnapshotDedup(ctx, project, src); err != nil {
			return res, err
		}
	}
	quotaStop := ""
	for page := 0; page < maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		// Backpressure: once this run has filled a project quota, stop before reading the next
		// page. Checkpoints cover only what was appended; the rest stays at the source.
		if page > 0 {
			if q := quota.reached(batch.Bytes, batch.Quarantined); q != "" {
				quotaStop = q
				break
			}
		}
		pg, err := conn.ReadPage(ctx, cursor, s.Cfg.IngestPageRecords)
		if err != nil {
			return res, fmt.Errorf("read page: %w", err)
		}
		if res.Pages == 0 {
			fresh = pg.Fresh
		}
		res.Pages++
		batch.Method = pg.Method
		completeness = pg.Completeness
		if pg.Watermark != "" {
			watermark = pg.Watermark
		}
		for k, v := range pg.Boundary {
			batch.Boundary[k] = v
		}
		for k, v := range pg.PartitionWatermarks {
			partWM[k] = v
		}
		snapshotState = nextSnapshotState(snapshotState, pg.Boundary)
		if err := s.ingestPage(ctx, project, src, salt, &batch, pg, &digests, seen, dd); err != nil {
			return res, err
		}
		// Gaps are durable before the checkpoints move past them: a failed write fails the read.
		for _, g := range pg.Gaps {
			g.ID, g.SourceID, g.Source = domain.NewID("gap"), id, src.Spec.SourceID
			if g.Kind == "" {
				g.Kind = gapKind(g)
			}
			if err := s.Store.Create(ctx, storage.KGap, project, g.ID, g); err != nil {
				return res, fmt.Errorf("record gap: %w", err)
			}
			res.Gaps = append(res.Gaps, g)
		}
		// Durable append done → commit checkpoints (monotonic, restart-safe).
		for part, cur := range pg.Next {
			if cursor[part] == cur {
				continue
			}
			cp := domain.Checkpoint{ID: id + "|" + part, SourceID: id, Partition: part, Cursor: cur, CommitBoundary: pg.Boundary[part], Seq: seqs[part] + 1, CommittedAt: s.Now()}
			if err := s.Store.CommitCheckpoint(ctx, project, cp, seqs[part]); err != nil {
				return res, Conflict("checkpoint moved concurrently: %v", err)
			}
			seqs[part]++
			cursor[part] = cur
		}
		if cm, ok := conn.(sources.Committer); ok {
			if err := cm.AfterCommit(ctx); err != nil {
				return res, err
			}
		}
		if pg.Done {
			reachedDone = true
			break
		}
		if s.stopRequested(ctx, project, id) {
			break
		}
	}
	// Stopped at max_pages before the connector reported the end: the unread remainder
	// (later pages, stream backlog) must not count as absent.
	if !reachedDone {
		completeness = "partial"
	}
	// A read stopped by a quota is partial and keeps an open quota gap until a later full read.
	if quotaStop != "" {
		batch.QuotaStopped = quotaStop
		g, err := s.recordQuotaGap(ctx, project, src, quotaStop, fmt.Sprintf("read stopped at a page boundary: the project's %s quota was reached (%s, with this read); "+
			"the unread remainder stays at the source after the checkpoint, so absence is not inferred from this source until a later full read",
			quotaStop, quota.describeWith(quotaStop, batch.Bytes, batch.Quarantined)))
		if err != nil {
			return res, fmt.Errorf("record quota gap: %w", err)
		}
		res.Gaps = append(res.Gaps, g)
	}
	// Streams: complete up to the minimum per-partition watermark, each the start of the
	// latest read that caught up with that partition's end offset (ADR-0004). A partition
	// that never caught up leaves the stream partial.
	mergedWM := src.PartitionWatermarks
	if len(partWM) > 0 {
		mergedWM = map[string]string{}
		for k, v := range src.PartitionWatermarks {
			mergedWM[k] = v
		}
		watermark = ""
		minWM, all := "", true
		for k, v := range partWM {
			if v != "" {
				mergedWM[k] = v
			}
			switch w := mergedWM[k]; {
			case w == "":
				all = false
			case minWM == "" || laterTime(minWM, w):
				minWM = w
			}
		}
		if all && minWM != "" {
			watermark = minWM
			if completeness == "partial" && reachedDone {
				completeness = "offset-watermark"
			}
		} else if completeness == "offset-watermark" {
			completeness = "partial"
		}
	}
	// A CDC snapshot in progress: rows it has not emitted yet are unknown, not absent.
	if snapshotState == "in-progress" && completeness != "partial" {
		completeness = "snapshot-in-progress"
	}
	readCompleteness := completeness
	// Quarantined records are records the source has but the ledger does not: until a later
	// full read covers them, absence cannot be inferred for their entity type (or for the
	// whole source when their type is unknown).
	if batch.Quarantined > 0 {
		for _, g := range quarantineGaps(src, batch, s.Now()) {
			if err := s.Store.Create(ctx, storage.KGap, project, g.ID, g); err != nil {
				return res, fmt.Errorf("record quarantine gap: %w", err)
			}
			res.Gaps = append(res.Gaps, g)
		}
	}
	if len(res.Gaps) > 0 {
		completeness = "gap"
	}
	// A read of the whole source from its start to its end without gaps or quarantined
	// records closes earlier gaps, with its start as boundary.
	batch.FullRead = fresh && reachedDone && len(res.Gaps) == 0 && batch.Quarantined == 0 && batch.Conflicts == 0 &&
		completeness != "partial" && completeness != "unknown" && completeness != "snapshot-in-progress" && completeness != ""
	sort.Strings(digests)
	batch.InputDigest = hashJSON(digests)
	batch.Completeness = completeness
	if dd != nil {
		if err := s.finishSnapshotDedup(ctx, project, dd, &batch, fresh && reachedDone && completeness == "snapshot-boundary"); err != nil {
			return res, err
		}
	}
	if batch.Revision, err = s.nextBatchRevision(ctx, project, id); err != nil {
		return res, err
	}
	if err := s.Store.Create(ctx, storage.KBatch, project, batch.ID, batch); err != nil {
		return res, err
	}
	// A complete snapshot read in full in this run defines which entities the source has:
	// keys it no longer contains are absent (rows deleted upstream), not stale-present.
	if fresh && reachedDone && (completeness == "declared-complete" || completeness == "snapshot-boundary") {
		keys := make([]string, 0, len(seen))
		for k := range seen {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sm := snapshotMembers{SourceID: id, Source: src.Spec.SourceID, BatchID: batch.ID, BatchRevision: batch.Revision, Keys: keys}
		if err := s.Store.Put(ctx, storage.KSnapshotMembers, project, id, sm); err != nil {
			return res, err
		}
	}
	state := domain.SrcCreated
	switch {
	case streaming:
		state = domain.SrcStreaming
	case batch.Quarantined > 0:
		state = domain.SrcQuarantined
	case len(res.Gaps) > 0:
		state = domain.SrcGapDetected
	}
	if !streaming && watermark == "" {
		watermark = batch.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	s.markSource(ctx, project, id, state, "", completeness, watermark)
	var cur domain.Source // fresh value: Update decodes the stored record into it
	if err := s.Store.Update(ctx, storage.KSource, project, id, &cur, func() error {
		cur.PartitionWatermarks, cur.SnapshotState, cur.LastErrorCode = mergedWM, snapshotState, ""
		cur.ConsecutiveFailures, cur.LastFailedAt = 0, nil
		return nil
	}); err != nil {
		return res, err
	}
	hist := domain.CompletenessState{ReadStart: readStart, BatchID: batch.ID, Completeness: readCompleteness, Watermark: watermark}
	if readCompleteness == "declared-complete" || readCompleteness == "snapshot-boundary" {
		hist.AsOf = batch.CreatedAt.UTC().Format(time.RFC3339Nano)
	}
	if err := s.recordCompleteness(ctx, project, src, hist); err != nil {
		return res, err
	}
	if err := s.closeGapsByReRead(ctx, project, id); err != nil {
		return res, err
	}
	res.Batch, res.Completeness = batch, completeness
	if quotaStop != "" {
		s.markQuotaLimited(ctx, project, id, quotaStop)
		s.Metrics.Inc(telemetry.MIngestBackpressure, project, quotaStop)
		s.audit(ctx, project, "source.ingest.backpressure", id, map[string]any{"batch": batch.ID, "quota": quotaStop, "limit": quota.limits[quotaStop],
			"used": quota.usage.of(quotaStop), "batch_bytes": batch.Bytes, "quarantined": batch.Quarantined, "pages": res.Pages})
	} else if src.QuotaLimited != "" {
		s.markQuotaLimited(ctx, project, id, "")
	}
	s.audit(ctx, project, "source.ingest", id, map[string]any{"batch": batch.ID, "accepted": batch.Accepted, "quarantined": batch.Quarantined, "conflicts": batch.Conflicts, "gaps": len(res.Gaps),
		"unchanged": batch.Unchanged, "deleted": batch.Deleted})
	return res, nil
}

// IsStreamingAdapter reports whether an adapter reads a continuous stream (CDC, Kafka,
// RabbitMQ mirror) that the connector daemon polls.
func IsStreamingAdapter(adapter string) bool {
	return strings.Contains(adapter, "debezium") || strings.Contains(adapter, "kafka") || strings.Contains(adapter, "rabbit")
}

// nextBatchRevision returns the next revision of a source's ingest batches from a monotonic
// per-source counter (updated atomically on the source record). A source without a counter
// yet continues after the highest revision of its existing batches.
func (s *Service) nextBatchRevision(ctx context.Context, project, id string) (int, error) {
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, id, &src); err != nil {
		return 0, err
	}
	floor := 0
	if src.BatchRevision == 0 {
		var prev []domain.IngestBatch
		if err := listAll(ctx, s.Store, storage.KBatch, project, map[string]any{"source_id": id}, &prev); err != nil {
			return 0, err
		}
		floor = len(prev)
		for _, b := range prev {
			floor = max(floor, b.Revision)
		}
	}
	rev := 0
	err := s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		src.BatchRevision = max(src.BatchRevision, floor) + 1
		rev = src.BatchRevision
		return nil
	})
	return rev, err
}

// markSource records the source state. A failed read (state FAILED, or a last error on a
// streaming source that stays STREAMING) sets completeness to unknown; a finished read
// records its completeness and watermark (snapshot sources: the read's start; streams: only
// the provider-derived watermark, never the wall clock).
//
// The state change follows the lifecycle table (nextSourceState): a stop requested during the
// read turns the end of the read into STOPPED, and a source paused or stopped meanwhile keeps
// that state.
func (s *Service) markSource(ctx context.Context, project, id, state, lastErr, completeness, watermark string) {
	var src domain.Source
	from, to := "", state
	ref := ""
	if lastErr != "" {
		ref = s.sourceErrorRef(ctx, project, id, lastErr)
	}
	_ = s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		from = src.State
		to, _ = nextSourceState(from, state)
		src.State, src.LastError, src.LastErrorRef, src.UpdatedAt = to, lastErr, ref, s.Now()
		switch {
		case state == domain.SrcFailed || lastErr != "":
			src.Completeness = "unknown"
		case completeness != "":
			src.Completeness = completeness
			src.Watermark = watermark
		}
		return nil
	})
	s.auditSourceState(ctx, project, id, from, to, nil)
}

// failRead records a failed read: the source state, the sanitized classification of the
// failure (infrastructure or not) and a completeness history entry for it.
func (s *Service) failRead(ctx context.Context, project string, src domain.Source, state string, err error, readStart time.Time) {
	s.markSource(ctx, project, src.ID, state, err.Error(), "", "")
	code := sources.InfraCode(err)
	var cur domain.Source
	cancelled := errors.Is(err, context.Canceled)
	_ = s.Store.Update(ctx, storage.KSource, project, src.ID, &cur, func() error {
		cur.LastErrorCode = code
		if !cancelled {
			now := s.Now()
			cur.ConsecutiveFailures++
			cur.LastFailedAt = &now
		}
		return nil
	})
	st := domain.CompletenessState{ReadStart: readStart, Completeness: "unknown", ErrorCode: code}
	if code != "" {
		st.Completeness = "infra_error"
	}
	if cancelled {
		return // a cancelled job is not a statement about the source
	}
	_ = s.recordCompleteness(ctx, project, src, st)
}

// nextSnapshotState follows the Debezium snapshot markers of a page: "complete" once the
// snapshot's last record was read, "in-progress" while snapshot records arrive.
func nextSnapshotState(cur string, boundary map[string]string) string {
	inProgress := false
	for _, v := range boundary {
		if strings.HasPrefix(v, "snapshot-complete@") {
			return "complete"
		}
		if strings.HasPrefix(v, "snapshot-in-progress@") {
			inProgress = true
		}
	}
	if inProgress {
		return "in-progress"
	}
	return cur
}

// quarantineGaps are the open gaps that keep a source with quarantined records from
// counting as complete: one per entity type of the quarantined records (scoping the gap to
// the rules that read that type), and one for the whole source for records of unknown type.
func quarantineGaps(src domain.Source, batch domain.IngestBatch, now time.Time) []domain.Gap {
	types := batch.QuarantinedTypes
	if len(types) == 0 {
		types = map[string]int{"": batch.Quarantined}
	}
	keys := make([]string, 0, len(types))
	for et := range types {
		keys = append(keys, et)
	}
	sort.Strings(keys)
	var out []domain.Gap
	for _, et := range keys {
		scope := "this source"
		if et != "" {
			scope = "entity type " + et + " of this source"
		}
		out = append(out, domain.Gap{ID: domain.NewID("gap"), SourceID: src.ID, Source: src.Spec.SourceID, Partition: "quarantine", From: batch.ID, To: batch.ID, Kind: GapQuarantine, EntityType: et,
			Reason: fmt.Sprintf("%d record(s) quarantined in batch %s; absence is not inferred from %s until a later full read covers them", types[et], batch.ID, scope), DetectedAt: now})
	}
	return out
}

func (s *Service) loadCursor(ctx context.Context, project, id string) (map[string]string, map[string]int64, error) {
	var cps []domain.Checkpoint
	if _, err := s.Store.List(ctx, storage.KCheckpoint, project, storage.ListQuery{Where: map[string]any{"source_id": id}, Limit: 100000}, &cps); err != nil {
		return nil, nil, err
	}
	cur, seq := map[string]string{}, map[string]int64{}
	for _, c := range cps {
		cur[c.Partition], seq[c.Partition] = c.Cursor, c.Seq
	}
	return cur, seq, nil
}

// snapshotMembers is the set of entity keys ("entity_type\x1fsource key") in the latest
// complete snapshot of a snapshot source, read in full by one ingest run.
type snapshotMembers struct {
	SourceID      string   `json:"source_id"`
	Source        string   `json:"source"`
	BatchID       string   `json:"batch_id"`
	BatchRevision int      `json:"batch_revision"`
	Keys          []string `json:"keys"`
}

func entityKey(entityType string, sourceKey *string, sourceKeyRef string) string {
	k := sourceKeyRef
	if sourceKey != nil {
		k = *sourceKey
	}
	return entityType + "\x1f" + k
}

// ingestPage normalizes one page and appends its events. Records are normalized with the
// approved schema version they carry (records of an unknown version are quarantined, SF-FR-10);
// quarantined input is kept in the restricted raw buffer when the project retains raw data;
// dd (SQL snapshots only, else nil) skips rows unchanged against the ledger.
func (s *Service) ingestPage(ctx context.Context, project string, src domain.Source, salt string, batch *domain.IngestBatch, pg sources.Page, digests *[]string, seen map[string]bool, dd *snapshotDedup) error {
	now := s.Now()
	project_ := project
	var pr domain.Project
	_ = s.Store.Get(ctx, storage.KProject, project, project, &pr)
	rawTTL := time.Duration(pr.Retention.RawDays) * 24 * time.Hour
	if rawTTL == 0 {
		rawTTL = 7 * 24 * time.Hour
	}
	if batch.QuarantinedTypes == nil {
		batch.QuarantinedTypes = map[string]int{}
	}
	versions := s.schemaVersions(ctx, project, src)
	for _, r := range pg.Rejects {
		q := domain.QuarantineRecord{ID: domain.NewID("qr"), SourceID: src.ID, BatchID: batch.ID, Index: r.Index, Reason: r.Reason, RawDigest: r.RawDigest, CreatedAt: now, ExpiresAt: now.Add(rawTTL),
			Partition: r.Partition, Offset: r.Offset}
		q.RawRef, q.RawKind = s.keepQuarantineRaw(ctx, project, pr, r.Raw, "row", rawTTL)
		if err := s.Store.Create(ctx, storage.KQuarantine, project_, q.ID, q); err != nil {
			return err
		}
		batch.Quarantined++
		batch.QuarantinedTypes[""]++
		batch.Count++
	}
	if src.Spec.Transform != nil && len(pg.Records) > 0 {
		// An approved, sandboxed transform plugin maps raw records to canonical fields; any
		// failure fails the page closed (nothing is appended, the checkpoint stays).
		recs, rejects, err := s.applyTransform(ctx, project, src, pg.Records)
		if err != nil {
			return err
		}
		pg.Records = recs
		for _, r := range rejects {
			q := domain.QuarantineRecord{ID: domain.NewID("qr"), SourceID: src.ID, BatchID: batch.ID, Index: r.Index, Reason: "transform_rejected", Detail: json.RawMessage(strconv.Quote(r.Reason)),
				RawDigest: r.RawDigest, CreatedAt: now, ExpiresAt: now.Add(rawTTL)}
			if err := s.Store.Create(ctx, storage.KQuarantine, project_, q.ID, q); err != nil {
				return err
			}
			batch.Quarantined++
			batch.QuarantinedTypes[""]++
			batch.Count++
		}
	}
	// Records are grouped by entity type and schema version, each group normalized with the
	// approved version it carries.
	byType := map[string][]sources.RawRecord{}
	order := []string{}
	for _, r := range pg.Records {
		gk := r.EntityType + "\x1f" + r.SchemaVersion
		if _, ok := byType[gk]; !ok {
			order = append(order, gk)
		}
		byType[gk] = append(byType[gk], r)
	}
	for _, gk := range order {
		recs := byType[gk]
		et, version, _ := strings.Cut(gk, "\x1f")
		batch.Count += len(recs)
		if _, ok := src.Spec.Keys[et]; !ok {
			for i := range recs {
				q := domain.QuarantineRecord{ID: domain.NewID("qr"), SourceID: src.ID, BatchID: batch.ID, Index: i, Reason: "unknown_entity_type", Field: et, RawDigest: hashJSON(recs[i]), CreatedAt: now, ExpiresAt: now.Add(rawTTL)}
				s.describeQuarantined(ctx, project, pr, &q, recs[i], rawTTL)
				if err := s.Store.Create(ctx, storage.KQuarantine, project_, q.ID, q); err != nil {
					return err
				}
				batch.Quarantined++
				batch.QuarantinedTypes[et]++
			}
			continue
		}
		var out normalizeOut
		if err := s.Engine.Call(ctx, "normalize", map[string]any{"schema": schemaForVersion(src.Spec, versions, et, version), "records": recs, "salt": salt}, &out); err != nil {
			return err
		}
		*digests = append(*digests, out.InputDigest)
		batch.Duplicates += out.Duplicates
		for _, q := range out.Quarantined {
			var idx int
			var qq struct {
				Reason    string          `json:"reason"`
				Field     *string         `json:"field"`
				Detail    json.RawMessage `json:"detail"`
				RawDigest string          `json:"raw_digest"`
				Identity  json.RawMessage `json:"identity"`
			}
			_ = json.Unmarshal(q[0], &idx)
			_ = json.Unmarshal(q[1], &qq)
			rec := domain.QuarantineRecord{ID: domain.NewID("qr"), SourceID: src.ID, BatchID: batch.ID, Index: idx, Reason: qq.Reason, Detail: qq.Detail, RawDigest: qq.RawDigest, CreatedAt: now, ExpiresAt: now.Add(rawTTL)}
			if qq.Field != nil {
				rec.Field = *qq.Field
			}
			if len(qq.Identity) > 0 && string(qq.Identity) != "null" {
				rec.Identity = qq.Identity
			}
			if idx >= 0 && idx < len(recs) {
				s.describeQuarantined(ctx, project, pr, &rec, recs[idx], rawTTL)
			}
			if err := s.Store.Create(ctx, storage.KQuarantine, project_, rec.ID, rec); err != nil {
				return err
			}
			batch.Quarantined++
			batch.QuarantinedTypes[et]++
			if qq.Reason == "offset_conflict" || qq.Reason == "event_id_conflict" {
				batch.Conflicts++
			}
		}
		evs := make([]domain.LedgerEvent, 0, len(out.Events))
		for i, raw := range out.Events {
			var h eventHead
			if err := json.Unmarshal(raw, &h); err != nil {
				return err
			}
			if seen != nil {
				seen[entityKey(h.EntityType, h.SourceKey, h.SourceKeyRef)] = true
			}
			if dd != nil {
				add, err := dd.observe(raw, src.Spec.EventID.Field != "")
				if err != nil {
					return err
				}
				if !add {
					batch.Unchanged++
					continue
				}
			}
			le := domain.LedgerEvent{Source: h.Source, Partition: h.Partition, EventID: h.EventID, ContentDigest: out.ContentDigests[i], Digest: h.Digest,
				EntityType: h.EntityType, ObservedTime: h.ObservedTime, BatchID: batch.ID, Event: raw}
			if h.Offset != nil {
				le.Offset = *h.Offset
			}
			evs = append(evs, le)
		}
		lr, err := s.Store.AppendEvents(ctx, project, evs)
		if err != nil {
			return err
		}
		batch.Accepted += len(lr.Inserted)
		for _, e := range lr.Inserted {
			batch.Bytes += int64(len(e.Event))
		}
		batch.Duplicates += lr.Duplicates + lr.Redelivered
		// Cross-batch conflict: same offset/event id with different content → quarantine + gap.
		for _, c := range lr.Conflicts {
			batch.Conflicts++
			batch.Quarantined++
			batch.QuarantinedTypes[et]++
			rec := domain.QuarantineRecord{ID: domain.NewID("qr"), SourceID: src.ID, BatchID: batch.ID, Reason: "ledger_conflict", Field: "event_id", RawDigest: c.Digest, CreatedAt: now, ExpiresAt: now.Add(rawTTL),
				Detail: json.RawMessage(strconv.Quote(c.Partition + "@" + c.Offset + " " + c.EventID))}
			if err := s.Store.Create(ctx, storage.KQuarantine, project_, rec.ID, rec); err != nil {
				return err
			}
			g := domain.Gap{ID: domain.NewID("gap"), SourceID: src.ID, Source: src.Spec.SourceID, Partition: c.Partition, From: c.Offset, To: c.Offset, Kind: GapLedgerConflict, EntityType: et,
				Reason: "conflicting content for an already ingested event", DetectedAt: now}
			if err := s.Store.Create(ctx, storage.KGap, project_, g.ID, g); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) ListGaps(ctx context.Context, project, sourceID string) ([]domain.Gap, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	if sourceID != "" {
		if err := s.visibleSource(ctx, project, sourceID); err != nil {
			return nil, err
		}
	}
	out := []domain.Gap{}
	q := storage.ListQuery{Limit: 10000}
	if sourceID != "" {
		q.Where = map[string]any{"source_id": sourceID}
	}
	_, err := s.Store.List(ctx, storage.KGap, project, q, &out)
	out = slices.DeleteFunc(out, func(g domain.Gap) bool { return !sourceAllowed(ctx, g.SourceID) })
	return out, err
}

// legacyRetentionGapReason marks the gap an earlier release opened when retention removed
// ledger events, including the events that defined current state. Those entities are only
// back in the ledger after a fresh complete read.
const legacyRetentionGapReason = "retention purged ledger events observed before the cutoff"

// streamResnapshot finds a complete Debezium snapshot a streaming source read after t. A
// stream has no snapshot membership, and an ordinary stream read continues at its
// checkpoint, so it never brings back entities whose events were purged; a Debezium snapshot
// emits every current row again. The snapshot counts when every batch from the one in which
// it was in progress first, up to the batch that read its last record ("snapshot-complete"
// boundary), was created after t, none of them recorded an offset gap, an unknown or partial
// read or a quarantined record, and the batch before the first one shows no snapshot in
// progress (so the snapshot did not begin before t). It returns the batch that read the
// snapshot's last record.
func streamResnapshot(all []domain.IngestBatch, t time.Time) (domain.IngestBatch, bool) {
	batches := append([]domain.IngestBatch(nil), all...)
	sort.SliceStable(batches, func(i, j int) bool {
		if batches[i].Revision != batches[j].Revision {
			return batches[i].Revision < batches[j].Revision
		}
		return batches[i].CreatedAt.Before(batches[j].CreatedAt)
	})
	boundary := func(b domain.IngestBatch, prefix string) bool {
		for _, v := range b.Boundary {
			if strings.HasPrefix(v, prefix) {
				return true
			}
		}
		return false
	}
	clean := func(b domain.IngestBatch) bool {
		switch b.Completeness {
		case "gap", "unknown", "partial", "":
			return false
		}
		return b.Quarantined == 0 && b.Revision > 0 && b.CreatedAt.After(t)
	}
	for i := len(batches) - 1; i >= 0; i-- {
		if !boundary(batches[i], "snapshot-complete@") || !clean(batches[i]) {
			continue
		}
		ok := true
		for j := i - 1; j >= 0 && boundary(batches[j], "snapshot-in-progress@"); j-- {
			if !clean(batches[j]) {
				ok = false
				break
			}
		}
		if ok {
			return batches[i], true
		}
	}
	return domain.IngestBatch{}, false
}

func (s *Service) ListCheckpoints(ctx context.Context, project, sourceID string) ([]domain.Checkpoint, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	if err := s.visibleSource(ctx, project, sourceID); err != nil {
		return nil, err
	}
	out := []domain.Checkpoint{}
	_, err := s.Store.List(ctx, storage.KCheckpoint, project, storage.ListQuery{Where: map[string]any{"source_id": sourceID}, Limit: 100000}, &out)
	return out, err
}

func (s *Service) ListQuarantine(ctx context.Context, project, sourceID string) ([]domain.QuarantineRecord, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, err
	}
	out := []domain.QuarantineRecord{}
	q := storage.ListQuery{Limit: 10000}
	if sourceID != "" {
		if err := s.visibleSource(ctx, project, sourceID); err != nil {
			return nil, err
		}
		q.Where = map[string]any{"source_id": sourceID}
	}
	_, err := s.Store.List(ctx, storage.KQuarantine, project, q, &out)
	return out, err
}

func (s *Service) ListBatches(ctx context.Context, project, sourceID string) ([]domain.IngestBatch, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	if err := s.visibleSource(ctx, project, sourceID); err != nil {
		return nil, err
	}
	out := []domain.IngestBatch{}
	_, err := s.Store.List(ctx, storage.KBatch, project, storage.ListQuery{Where: map[string]any{"source_id": sourceID}, Limit: 10000}, &out)
	return out, err
}

// ReceiveWebhook verifies and ingests a signed push. The webhook secret is resolved from the
// source's secretRef; authentication is the signature, not a bearer token.
func (s *Service) ReceiveWebhook(ctx context.Context, project, sourceID, sig, nonce string, body []byte) (int, error) {
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, sourceID, &src); err != nil {
		return 0, NotFound()
	}
	if src.Spec.Adapter != "webhook-v1" || !src.Approved || src.Revoked || src.State == domain.SrcPaused || src.State == domain.SrcStopped {
		return 0, NotFound()
	}
	secret, err := s.sourceEnv(project).Secrets.Resolve(src.Spec.SecretRef)
	if err != nil || secret == "" {
		// The sender only learns "unavailable"; the operator log names the fix (for example an
		// env:// name that must become SF_SECRET_<PROJECT>__*). Never the value.
		if err != nil {
			slog.Warn("webhook secret unavailable", "project", project, "source", src.Spec.SourceID, "error", err.Error())
		}
		return 0, Denied("webhook secret unavailable")
	}
	recs, err := sources.VerifyWebhook(ctx, src.Spec, []byte(secret), sig, nonce, body, s.Now(), s.nonceStore(project))
	if err != nil {
		if errors.Is(err, sources.ErrWebhookReplay) {
			return 0, Conflict("%v", err)
		}
		if errors.Is(err, sources.ErrWebhookBody) {
			return 0, &Error{Code: CodeInvalidInput, Status: 400, Message: err.Error()}
		}
		return 0, errf(CodeUnauthenticated, 401, "%v", err)
	}
	// The replay keys were recorded by the verification. A delivery that is not ingested
	// releases them, so the sender's retry of the same signed body is accepted; a delivery
	// that was ingested keeps them, so a replay is refused.
	release := func() {
		ns := s.nonceStore(project)
		for _, k := range sources.WebhookReplayKeys(src.Spec, sig, nonce) {
			_ = ns.Release(context.WithoutCancel(ctx), k)
		}
	}
	// A push over a project quota is refused unacknowledged: the replay keys are released,
	// so the sender's retry is accepted once there is room (nothing acknowledged is dropped).
	quota, err := s.loadQuotaState(ctx, project)
	if err != nil {
		release()
		return 0, err
	}
	if q := quota.reached(0, 0); q != "" {
		release()
		s.Metrics.Inc(telemetry.MIngestQuotaRefused, project, q, "push")
		s.audit(ctx, project, "webhook.refused", src.ID, map[string]any{"quota": q, "used": quota.usage.of(q), "limit": quota.limits[q]})
		return 0, quotaRefusal(project, q, quota.describe(q), "the delivery was not acknowledged and its replay keys were released, so the sender's retry is accepted")
	}
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		release()
		return 0, err
	}
	batch := domain.IngestBatch{ID: domain.NewID("bat"), SourceID: src.ID, Method: "push", CreatedAt: s.Now(), Completeness: "unknown"}
	// Push batches take their revision from the same monotonic per-source counter as pulls,
	// before anything is appended, so a counter failure ingests nothing.
	if batch.Revision, err = s.nextBatchRevision(ctx, project, src.ID); err != nil {
		release()
		return 0, err
	}
	digests := []string{}
	if err := s.ingestPage(ctx, project, src, salt, &batch, sources.Page{Records: recs}, &digests, nil, nil); err != nil {
		release()
		return 0, err
	}
	batch.InputDigest = hashJSON(digests)
	// The gap and the batch are durable before the delivery is acknowledged; on failure the
	// replay keys are released so the sender's retry is ingested again (duplicates dedup).
	if batch.Quarantined > 0 {
		for _, g := range quarantineGaps(src, batch, s.Now()) {
			if err := s.Store.Create(ctx, storage.KGap, project, g.ID, g); err != nil {
				release()
				return 0, err
			}
		}
	}
	if err := s.Store.Create(ctx, storage.KBatch, project, batch.ID, batch); err != nil {
		release()
		return 0, err
	}
	s.audit(ctx, project, "webhook.receive", src.ID, map[string]int{"accepted": batch.Accepted, "quarantined": batch.Quarantined})
	s.observeBatch(project, src.ID, batch, min(batch.Quarantined, 1))
	return batch.Accepted, nil
}
