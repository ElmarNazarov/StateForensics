// Package domain holds the metadata model (spec §7) shared by API, CLI, MCP and workers.
package domain

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

// NewID returns a time-sortable opaque identifier with a kind prefix.
func NewID(prefix string) string {
	return prefix + "_" + strings.ToLower(ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String())
}

type Role string

const (
	RoleOwner     Role = "owner"
	RoleAdmin     Role = "admin"
	RoleReviewer  Role = "reviewer"
	RoleDeveloper Role = "developer"
	RoleOperator  Role = "operator"
	RoleAuditor   Role = "auditor"
	RoleService   Role = "service"
)

func ValidRole(r Role) bool {
	switch r {
	case RoleOwner, RoleAdmin, RoleReviewer, RoleDeveloper, RoleOperator, RoleAuditor, RoleService:
		return true
	}
	return false
}

// Retention is per-project (§17.3). AuditDays is enforced by audit retention: expired
// events are pruned from the head of the hash chain behind a signed checkpoint, and expired
// events that cannot be pruned yet have their detail redacted to its digest. A legal hold
// stops every purge, prune and redaction of the project.
type Retention struct {
	SanitizedDays int  `json:"sanitized_days"`
	RawDays       int  `json:"raw_days"`
	AuditDays     int  `json:"audit_days"`
	LegalHold     bool `json:"legal_hold"`
	// LegalHoldReason, LegalHoldBy and LegalHoldAt record who placed the current hold and why.
	LegalHoldReason string     `json:"legal_hold_reason,omitempty"`
	LegalHoldBy     string     `json:"legal_hold_by,omitempty"`
	LegalHoldAt     *time.Time `json:"legal_hold_at,omitempty"`
}

// Retention bounds (days). Values outside them are refused on create and on change.
const (
	MinSanitizedDays, MaxSanitizedDays = 1, 3650
	MinRawDays, MaxRawDays             = 1, 365
	MinAuditDays, MaxAuditDays         = 30, 3650
)

// DefaultRetention follows §17.3: 30d sanitized, 7d raw quarantine, 90d audit.
func DefaultRetention() Retention { return Retention{SanitizedDays: 30, RawDays: 7, AuditDays: 90} }

type Project struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	Retention Retention `json:"retention"`
	// Salt for key tokenization; never returned by the API.
	Salt       string        `json:"salt,omitempty"`
	AIEnabled  bool          `json:"ai_enabled"`
	AIProvider string        `json:"ai_provider"`
	Limits     ProjectLimits `json:"limits,omitzero"`
}

// ProjectLimits are per-project resource limits. Zero means the deployment default; a
// project value never exceeds the deployment maximum (server-enforced, §17.1).
type ProjectLimits struct {
	// ReconcileEventBudget caps the ledger events one reconciliation may stream to the engine.
	ReconcileEventBudget int `json:"reconcile_event_budget,omitempty"`
	// Ingest quotas (§11 quarantine overflow, §17.3 storage budgets). A read that starts over
	// a quota is refused and recorded as an open gap; a read that reaches one stops at the
	// next page boundary (backpressure) and leaves the unread remainder at the source.
	// QuarantineRecords caps the open (not reprocessed, unexpired) quarantined records.
	QuarantineRecords int64 `json:"quarantine_records,omitempty"`
	// StorageBytes caps the project's stored bytes: CAS artifacts that have not expired plus
	// the ledger record bytes appended by ingestion (less those removed by retention).
	StorageBytes int64 `json:"storage_bytes,omitempty"`
	// IngestBytes caps the ledger record bytes appended per ingest period (UTC-aligned,
	// deployment-configured; one day by default).
	IngestBytes int64 `json:"ingest_bytes,omitempty"`
}

type Membership struct {
	ProjectID string    `json:"project_id"`
	Subject   string    `json:"subject"`
	Role      Role      `json:"role"`
	Scopes    []string  `json:"scopes,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// GrantedBy is the subject that added or last changed this membership.
	GrantedBy string `json:"granted_by,omitempty"`
	// ExpiresAt ends a temporary membership (break-glass); expired memberships grant nothing.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// BreakGlass marks an explicit, audited, expiring emergency grant to a global admin.
	BreakGlass bool   `json:"break_glass,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// Source lifecycle (§7).
const (
	SrcCreated      = "CREATED"
	SrcValidating   = "VALIDATING"
	SrcSnapshotting = "SNAPSHOTTING"
	SrcStreaming    = "STREAMING"
	SrcPaused       = "PAUSED"
	SrcGapDetected  = "GAP_DETECTED"
	SrcQuarantined  = "QUARANTINED"
	SrcStopping     = "STOPPING"
	SrcStopped      = "STOPPED"
	SrcFailed       = "FAILED"
)

// SourceTransitions is the source lifecycle transition table (§7): from-state → states it may
// move to. VALIDATING is entered by a connection test, SNAPSHOTTING by a read, QUARANTINED by a
// read that quarantined records (until their gap is resolved or they are reprocessed),
// STOPPING by a stop requested while a read runs (the read ends after its current page and the
// source becomes STOPPED). STOPPED is final for reading until streaming is started again.
var SourceTransitions = map[string][]string{
	SrcCreated:      {SrcValidating, SrcSnapshotting, SrcStreaming, SrcPaused, SrcStopping, SrcStopped, SrcFailed},
	SrcValidating:   {SrcCreated, SrcSnapshotting, SrcStreaming, SrcGapDetected, SrcQuarantined, SrcPaused, SrcFailed, SrcStopping, SrcStopped},
	SrcSnapshotting: {SrcCreated, SrcStreaming, SrcGapDetected, SrcQuarantined, SrcFailed, SrcPaused, SrcStopping, SrcStopped},
	SrcStreaming:    {SrcValidating, SrcSnapshotting, SrcStreaming, SrcPaused, SrcStopping, SrcStopped, SrcFailed},
	SrcPaused:       {SrcValidating, SrcStreaming, SrcStopping, SrcStopped},
	SrcGapDetected:  {SrcValidating, SrcSnapshotting, SrcCreated, SrcStreaming, SrcQuarantined, SrcPaused, SrcStopping, SrcStopped, SrcFailed},
	SrcQuarantined:  {SrcValidating, SrcSnapshotting, SrcCreated, SrcGapDetected, SrcStreaming, SrcPaused, SrcStopping, SrcStopped, SrcFailed},
	SrcStopping:     {SrcStopped, SrcFailed},
	SrcStopped:      {SrcValidating, SrcStreaming},
	SrcFailed:       {SrcValidating, SrcSnapshotting, SrcCreated, SrcStreaming, SrcPaused, SrcStopping, SrcStopped, SrcFailed},
}

// CanTransitionSource reports whether the lifecycle table allows from → to (staying in the
// same state is always allowed).
func CanTransitionSource(from, to string) bool {
	if from == "" {
		from = SrcCreated
	}
	if from == to {
		return true
	}
	for _, s := range SourceTransitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

type FieldDef struct {
	Type       string   `json:"type"`
	Unit       string   `json:"unit,omitempty"`
	Scale      *int     `json:"scale,omitempty"`
	Source     string   `json:"source,omitempty"`
	NullTokens []string `json:"nullTokens,omitempty"`
	// Items is the element type of a list or set field (a scalar type).
	Items *FieldDef `json:"items,omitempty"`
}

type TimeSpec struct {
	ObservedZone       string `json:"observedZone"`
	AllowedLateSeconds int    `json:"allowedLateSeconds"`
	ClockUncertaintyMs int    `json:"clockUncertaintyMs,omitempty"`
	EventTimeField     string `json:"eventTimeField,omitempty"`
	DSTPolicy          string `json:"dstPolicy,omitempty"`
}

type EventIDSpec struct {
	Field            string `json:"field,omitempty"`
	OffsetField      string `json:"offsetField,omitempty"`
	PartitionField   string `json:"partitionField,omitempty"`
	CausationField   string `json:"causationField,omitempty"`
	CorrelationField string `json:"correlationField,omitempty"`
	TraceField       string `json:"traceField,omitempty"`
	SpanField        string `json:"spanField,omitempty"`
	ParentSpanField  string `json:"parentSpanField,omitempty"`
	TransactionField string `json:"transactionField,omitempty"`
	OpField          string `json:"opField,omitempty"`
	// MessageKeyField (kafka-v1, debezium-*) names a declared field that receives the Kafka
	// record key (Debezium: the key payload as canonical JSON; binary keys base64:...).
	MessageKeyField string `json:"messageKeyField,omitempty"`
}

type SourceScope struct {
	Tables     []string `json:"tables,omitempty"`
	EntitySets []string `json:"entitySets,omitempty"`
	Topics     []string `json:"topics,omitempty"`
	Queue      string   `json:"queue,omitempty"`
	// MirrorOf (rabbitmq-mirror-v1) names the business queue that Queue mirrors. It is the
	// approved declaration that Queue is a dedicated copy StateForensics may drain; the
	// business queue itself is never read.
	MirrorOf      string `json:"mirrorOf,omitempty"`
	ConsumerGroup string `json:"consumerGroup,omitempty"`
	// EntityType is the declared entity type of every record (or of records whose table,
	// topic or entity set EntityTypeMap does not list).
	EntityType string `json:"entityType,omitempty"`
	// EntityTypeMap maps a table (SQL, XLSX sheet), topic (Debezium, Kafka) or entity set
	// (REST, OData) of the scope to a declared entity type (a key of keys).
	EntityTypeMap map[string]string `json:"entityTypeMap,omitempty"`
}

type Limits struct {
	MaxBytes   int64 `json:"maxBytes,omitempty"`
	MaxRows    int   `json:"maxRows,omitempty"`
	MaxColumns int   `json:"maxColumns,omitempty"`
}

// FormatSpec declares how a file source is decoded.
type FormatSpec struct {
	// Encoding of a CSV file: utf-8 (default), windows-1251 or latin1 (ISO-8859-1).
	Encoding string `json:"encoding,omitempty"`
}

// SourceSpec v1 (schemas/source/source-spec.v1.schema.json).
type SourceSpec struct {
	Project              string              `json:"project"`
	SourceID             string              `json:"sourceId"`
	Adapter              string              `json:"adapter"`
	Location             string              `json:"location,omitempty"`
	Scope                SourceScope         `json:"scope,omitempty"`
	SchemaVersion        string              `json:"schemaVersion"`
	CheckpointRef        string              `json:"checkpointRef,omitempty"`
	SecretRef            string              `json:"secretRef,omitempty"`
	PIIPolicy            string              `json:"piiPolicy,omitempty"`
	FieldClassifications map[string]string   `json:"fieldClassifications,omitempty"`
	Time                 TimeSpec            `json:"time"`
	Keys                 map[string][]string `json:"keys"`
	Fields               map[string]FieldDef `json:"fields,omitempty"`
	EventID              EventIDSpec         `json:"eventId,omitempty"`
	Completeness         string              `json:"completeness,omitempty"`
	Limits               Limits              `json:"limits,omitempty"`
	Format               FormatSpec          `json:"format,omitzero"`
	// SchemaVersionField names the record field that carries the record's schema version;
	// without it every record carries SchemaVersion. A record whose version is not an approved
	// version of the source is quarantined (SF-FR-10).
	SchemaVersionField string `json:"schemaVersionField,omitempty"`
	// SchemaCompatibility is the rule a revision with a new schemaVersion must satisfy against
	// the current one: backward (default), full or none.
	SchemaCompatibility string `json:"schemaCompatibility,omitempty"`
	// Auth selects how REST/OData adapters authenticate with the secret (default: bearer).
	Auth *HTTPAuth `json:"auth,omitempty"`
	// Transform optionally maps raw records to canonical fields through an approved,
	// sandboxed transform plugin (SF-FR-37).
	Transform *SourceTransform `json:"transform,omitempty"`
	// Delta declares how a rest-v1 source takes back the opaque delta token of its previous
	// response (SF-FR-05). Without it such a token is recorded but not sent.
	Delta *RESTDelta `json:"delta,omitempty"`
}

// RESTDelta declares the incremental-token protocol of a REST source: the response field that
// carries the opaque token (default delta_token) and where the next pull sends it back, either
// as a query parameter or as a request header (exactly one). A token the server answers with
// 410 Gone has expired: the collection is re-read in full. Any other 4xx refusal of the token
// is a gap; the next read re-reads the collection in full.
type RESTDelta struct {
	TokenField string `json:"tokenField,omitempty"`
	QueryParam string `json:"queryParam,omitempty"`
	Header     string `json:"header,omitempty"`
}

// HTTPAuth is the authentication of a REST/OData read adapter. bearer: the secret is the
// token. basic: the secret is "user:password" (1C OData publications). oauth2-client-
// credentials: the secret is "client_id:client_secret", exchanged at TokenURL (an egress-
// allowlisted host) for a short-lived token with Scopes; refreshed once on 401.
type HTTPAuth struct {
	Type     string   `json:"type"`
	TokenURL string   `json:"tokenUrl,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
}

type Source struct {
	ID             string     `json:"id"`
	ProjectID      string     `json:"project_id"`
	Spec           SourceSpec `json:"spec"`
	State          string     `json:"state"`
	Capabilities   []string   `json:"capabilities"`
	AdapterVersion string     `json:"adapter_version"`
	Approved       bool       `json:"approved"`
	ApprovedBy     string     `json:"approved_by,omitempty"`
	// CreatedBy registered the source; they may not approve it themselves (four-eyes) unless
	// the deployment allows self-approval.
	CreatedBy string `json:"created_by,omitempty"`
	// SpecRevision counts approved spec revisions (0 = the registered spec).
	SpecRevision int       `json:"spec_revision,omitempty"`
	SpecHash     string    `json:"spec_hash"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	LastError    string    `json:"last_error,omitempty"`
	// LastErrorRef is the correlation reference of the server log entry with the full text of
	// LastError; callers without evidence.read see only LastErrorCode and this reference.
	LastErrorRef string `json:"last_error_ref,omitempty"`
	Watermark    string `json:"watermark,omitempty"`
	Completeness string `json:"completeness"`
	Revoked      bool   `json:"revoked"`
	// BatchRevision is the revision of the source's latest ingest batch (a monotonic counter).
	BatchRevision int `json:"batch_revision,omitempty"`
	// HistoryPurgedUntil is set when retention removed superseded ledger events: the state of
	// some entity before this time (RFC 3339) is no longer fully recorded, so a reconciliation
	// with an earlier cutoff cannot treat the source as complete.
	HistoryPurgedUntil string `json:"history_purged_until,omitempty"`
	// HistoryPurgedUntilByEntityType is the retention horizon per source entity type ("" for
	// events without an entity type). When present it replaces HistoryPurgedUntil for
	// completeness: a cutoff before the horizon of one entity type affects only the rules
	// that read that entity type of the source. HistoryPurgedUntil stays the latest of them.
	HistoryPurgedUntilByEntityType map[string]string `json:"history_purged_until_by_entity_type,omitempty"`
	// LastErrorCode classifies the last failed read: network, timeout, auth, tls (an
	// infrastructure failure, reported as INFRA_ERROR) or empty (a data/unknown failure).
	LastErrorCode string `json:"last_error_code,omitempty"`
	// PartitionWatermarks (streams): per partition, the start time of the latest read that
	// caught up with the partition's end offset. The source watermark is their minimum.
	PartitionWatermarks map[string]string `json:"partition_watermarks,omitempty"`
	// SnapshotState (CDC): "in-progress" while a Debezium snapshot is being emitted (rows not
	// yet emitted are unknown), "complete" after its last record.
	SnapshotState string `json:"snapshot_state,omitempty"`
	// ConsecutiveFailures counts the reads that failed in a row since the last successful
	// read, and LastFailedAt is the end of the latest failed read. The connector daemon backs
	// off polling a streaming source that keeps failing.
	ConsecutiveFailures int        `json:"consecutive_failures,omitempty"`
	LastFailedAt        *time.Time `json:"last_failed_at,omitempty"`
	// QuotaLimited names the project quota (quarantine_records, storage_bytes, ingest_bytes)
	// that refused or stopped the source's latest read; empty after a read no quota limited.
	QuotaLimited   string     `json:"quota_limited,omitempty"`
	QuotaLimitedAt *time.Time `json:"quota_limited_at,omitempty"`
	// LedgerBytesPurged counts ledger record bytes of this source removed by retention; they
	// no longer count towards the project's storage quota.
	LedgerBytesPurged int64 `json:"ledger_bytes_purged,omitempty"`
}

// CompletenessState is one entry of a source's completeness history, recorded when a read
// ends (successfully or not). Reconciliations evaluate completeness as known at their
// knowledge time from this history (ADR-0004), never from state learned later.
type CompletenessState struct {
	ID         string    `json:"id"`
	SourceID   string    `json:"source_id"`
	Source     string    `json:"source"`
	RecordedAt time.Time `json:"recorded_at"`
	ReadStart  time.Time `json:"read_start"`
	BatchID    string    `json:"batch_id,omitempty"`
	// Completeness of the read before gaps: declared-complete, snapshot-boundary,
	// offset-watermark, heuristic, partial, snapshot-in-progress, unknown or infra_error.
	Completeness string `json:"completeness"`
	// AsOf is the boundary of a complete read (its start): complete only as of this instant.
	AsOf      string `json:"as_of,omitempty"`
	Watermark string `json:"watermark,omitempty"`
	ErrorCode string `json:"error_code,omitempty"`
}

type Checkpoint struct {
	ID              string    `json:"id"`
	SourceID        string    `json:"source_id"`
	Partition       string    `json:"partition"`
	Cursor          string    `json:"cursor"`
	SnapshotVersion string    `json:"snapshot_version,omitempty"`
	CommitBoundary  string    `json:"commit_boundary,omitempty"`
	Seq             int64     `json:"seq"`
	CommittedAt     time.Time `json:"committed_at"`
}

type Gap struct {
	ID         string    `json:"id"`
	SourceID   string    `json:"source_id"`
	Source     string    `json:"source"`
	Partition  string    `json:"partition"`
	From       string    `json:"from"`
	To         string    `json:"to"`
	Reason     string    `json:"reason"`
	DetectedAt time.Time `json:"detected_at"`
	Resolved   bool      `json:"resolved"`
	ResolvedBy string    `json:"resolved_by,omitempty"`
	// Kind: offset_discontinuity, retention, unreadable_page, checkpoint_skip,
	// legacy_retention, quarantine, ledger_conflict or quota (a read refused or stopped by a
	// project quota; empty: derived from the reason).
	Kind string `json:"kind,omitempty"`
	// EntityType scopes the gap to one entity type of the source (quarantined records of a
	// known type); empty: the whole source.
	EntityType string `json:"entity_type,omitempty"`
	// A gap is closed only by a later read of the source in full (re-read, re-snapshot)
	// with a boundary: cutoffs at or after ClosedBoundary are covered by that read, earlier
	// cutoffs keep the gap.
	ClosedByBatch  string     `json:"closed_by_batch,omitempty"`
	ClosedBoundary string     `json:"closed_boundary,omitempty"`
	ClosedAt       *time.Time `json:"closed_at,omitempty"`
	ResolvedAt     *time.Time `json:"resolved_at,omitempty"`
	// Attestation is a four-eyes accepted-loss decision with evidence: the loss is bounded
	// to [LossFrom, LossTo] (open-ended without LossTo); cutoffs inside it stay incomplete.
	Attestation *GapAttestation `json:"attestation,omitempty"`
}

type GapAttestation struct {
	RequestedBy string     `json:"requested_by"`
	RequestedAt time.Time  `json:"requested_at"`
	Evidence    string     `json:"evidence"`
	Note        string     `json:"note,omitempty"`
	LossFrom    string     `json:"loss_from"`
	LossTo      string     `json:"loss_to,omitempty"`
	ApprovedBy  string     `json:"approved_by,omitempty"`
	ApprovedAt  *time.Time `json:"approved_at,omitempty"`
}

type QuarantineRecord struct {
	ID        string          `json:"id"`
	SourceID  string          `json:"source_id"`
	BatchID   string          `json:"batch_id"`
	Index     int             `json:"index"`
	Reason    string          `json:"reason"`
	Field     string          `json:"field,omitempty"`
	Detail    json.RawMessage `json:"detail,omitempty"`
	RawDigest string          `json:"raw_digest"`
	// RawRef is the artifact id of the raw input in the restricted CAS buffer (kept only when
	// the project's raw_days is above 0, at most 64 KiB, expiring with ExpiresAt). Reading it
	// needs the raw-read permission.
	RawRef        string `json:"raw_ref,omitempty"`
	RawKind       string `json:"raw_kind,omitempty"` // record (re-normalizable) | row (connector reject, inspection only)
	EntityType    string `json:"entity_type,omitempty"`
	SchemaVersion string `json:"schema_version,omitempty"`
	Partition     string `json:"partition,omitempty"`
	Offset        string `json:"offset,omitempty"`
	// Identity is the engine's identity event of the quarantined record (key fields only)
	// when its key fields normalise. Reconciliation treats that entity's state in the source
	// as unknown while the quarantine is open, so an older agreeing record is never MATCHED.
	Identity  json.RawMessage `json:"identity,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	ExpiresAt time.Time       `json:"expires_at"`
	// Status is open (default), reprocessed (re-normalized and appended after a revision) or
	// still open with the latest Reason after a failed reprocess.
	Status         string     `json:"status,omitempty"`
	ReprocessedBy  string     `json:"reprocessed_by,omitempty"`
	ReprocessedAt  *time.Time `json:"reprocessed_at,omitempty"`
	ReprocessBatch string     `json:"reprocess_batch,omitempty"`
	ReprocessedAs  string     `json:"reprocessed_as,omitempty"` // schema version used
}

type IngestBatch struct {
	ID           string            `json:"id"`
	SourceID     string            `json:"source_id"`
	Revision     int               `json:"revision"`
	Method       string            `json:"method"`
	Count        int               `json:"count"`
	Accepted     int               `json:"accepted"`
	Quarantined  int               `json:"quarantined"`
	Duplicates   int               `json:"duplicates"`
	Conflicts    int               `json:"conflicts"`
	InputDigest  string            `json:"input_digest"`
	Boundary     map[string]string `json:"boundary,omitempty"`
	Completeness string            `json:"completeness"`
	CreatedAt    time.Time         `json:"created_at"`
	// QuarantinedTypes counts quarantined records per entity type ("" = unknown type).
	QuarantinedTypes map[string]int `json:"quarantined_types,omitempty"`
	// FullRead: this run read the source in full from its start to its end without gaps or
	// quarantined records. It closes earlier gaps with its start (CreatedAt) as boundary.
	FullRead bool `json:"full_read,omitempty"`
	// Unchanged counts rows of a SQL snapshot read whose content equals the source's current
	// ledger state (observed, recorded in the read's membership manifest, not appended).
	Unchanged int `json:"unchanged,omitempty"`
	// Deleted counts explicit DELETE events appended for keys a complete SQL snapshot read no
	// longer contains.
	Deleted int `json:"deleted,omitempty"`
	// Bytes is the size of the ledger records this batch appended (canonical event JSON);
	// it counts towards the project's storage and ingest-bytes quotas.
	Bytes int64 `json:"bytes,omitempty"`
	// QuotaStopped names the project quota that stopped this read at a page boundary
	// (backpressure): the unread remainder stays at the source behind the checkpoint.
	QuotaStopped string `json:"quota_stopped,omitempty"`
}

// SchemaVersion is one approved schema version of a source (§7 schema_versions): its field
// set and keys are immutable once approved; records of that version are normalized with them.
type SchemaVersion struct {
	ID            string              `json:"id"`
	ProjectID     string              `json:"project_id"`
	SourceID      string              `json:"source_id"`
	Source        string              `json:"source"`
	Version       string              `json:"version"`
	Fields        map[string]FieldDef `json:"fields"`
	Keys          map[string][]string `json:"keys"`
	Compatibility string              `json:"compatibility"`
	SpecRevision  int                 `json:"spec_revision"`
	SpecHash      string              `json:"spec_hash"`
	Status        string              `json:"status"` // approved
	CreatedBy     string              `json:"created_by,omitempty"`
	ApprovedBy    string              `json:"approved_by,omitempty"`
	CreatedAt     time.Time           `json:"created_at"`
}

// SourceRevision is a proposed change of a source's spec (new schema version, mapping,
// scope or limits). It takes effect only after a reviewer other than its author approves it;
// the source keeps its id, checkpoints and ledger history.
type SourceRevision struct {
	ID           string     `json:"id"`
	ProjectID    string     `json:"project_id"`
	SourceID     string     `json:"source_id"`
	Revision     int        `json:"revision"`
	BaseSpecHash string     `json:"base_spec_hash"`
	Spec         SourceSpec `json:"spec"`
	SpecHash     string     `json:"spec_hash"`
	Changes      []string   `json:"changes"`
	Status       string     `json:"status"` // proposed | approved | superseded
	Reason       string     `json:"reason,omitempty"`
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	ApprovedBy   string     `json:"approved_by,omitempty"`
	ApprovedAt   *time.Time `json:"approved_at,omitempty"`
}

// ColumnInfo is one discovered column of a source table, sheet or file.
type ColumnInfo struct {
	Table    string `json:"table,omitempty"`
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Nullable *bool  `json:"nullable,omitempty"`
}

// SourceProfile is the discovered schema and profile of a source, kept from its latest
// successful validation (SF-FR-04 "schema/profile preserved").
type SourceProfile struct {
	ID           string           `json:"id"`
	ProjectID    string           `json:"project_id"`
	SourceID     string           `json:"source_id"`
	SpecHash     string           `json:"spec_hash"`
	DiscoveredAt time.Time        `json:"discovered_at"`
	Capabilities []string         `json:"capabilities"`
	Fields       []string         `json:"fields"`
	Columns      []ColumnInfo     `json:"columns,omitempty"`
	RowCounts    map[string]int64 `json:"row_counts,omitempty"`
	EntityTypes  []string         `json:"entity_types"`
	Partitions   []string         `json:"partitions"`
	ReadScopes   []string         `json:"read_scopes"`
	Privileges   string           `json:"privileges,omitempty"`
	Warnings     []string         `json:"warnings"`
}

// LedgerEvent is a stored canonical event (sanitized JSON) with its delivery coordinates.
type LedgerEvent struct {
	ProjectID     string          `json:"project_id"`
	Source        string          `json:"source"`
	Partition     string          `json:"partition"`
	Offset        string          `json:"offset,omitempty"`
	EventID       string          `json:"event_id"`
	ContentDigest string          `json:"content_digest"`
	Digest        string          `json:"digest"`
	EntityType    string          `json:"entity_type"`
	ObservedTime  string          `json:"observed_time"`
	BatchID       string          `json:"batch_id"`
	Seq           int64           `json:"seq"`
	Event         json.RawMessage `json:"event"`
}

type RuleSet struct {
	ID         string          `json:"id"`
	ProjectID  string          `json:"project_id"`
	Name       string          `json:"name"`
	Version    int             `json:"version"`
	Spec       json.RawMessage `json:"spec"`
	Hash       string          `json:"hash"`
	Status     string          `json:"status"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
	ApprovedBy string          `json:"approved_by,omitempty"`
	ApprovedAt *time.Time      `json:"approved_at,omitempty"`
	Errors     []string        `json:"errors,omitempty"`
	// Warnings are accepted findings of rule validation worth a reviewer's attention (e.g.
	// lifecycle-gated authorities on different records that may both apply).
	Warnings []string `json:"warnings,omitempty"`
	// Policy the approval was made under (version and hash of the project policy).
	PolicyVersion int    `json:"policy_version,omitempty"`
	PolicyHash    string `json:"policy_hash,omitempty"`
}

type CrosswalkEntry struct {
	Source     string `json:"source"`
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
	LogicalID  string `json:"logicalId"`
	Status     string `json:"status"`
	ValidFrom  string `json:"validFrom,omitempty"`
	ValidTo    string `json:"validTo,omitempty"`
	Confidence string `json:"confidence,omitempty"`
	ReviewID   string `json:"reviewId,omitempty"`
}

type CrosswalkRevision struct {
	ID        string           `json:"id"`
	ProjectID string           `json:"project_id"`
	Revision  int              `json:"revision"`
	Parent    int              `json:"parent_revision"`
	Entries   []CrosswalkEntry `json:"entries"`
	CreatedBy string           `json:"created_by"`
	CreatedAt time.Time        `json:"created_at"`
	Reason    string           `json:"reason"`
}

type MatchCandidate struct {
	ID               string             `json:"id"`
	ProjectID        string             `json:"project_id"`
	ReconciliationID string             `json:"reconciliation_id"`
	EntityType       string             `json:"entity_type"`
	RecordRef        string             `json:"record_ref"`
	Source           string             `json:"source"`
	ExternalID       string             `json:"external_id"`
	LogicalID        string             `json:"logical_id"`
	Score            float64            `json:"score"`
	Components       map[string]float64 `json:"components"`
	Reason           string             `json:"reason"`
	Decision         string             `json:"decision"`
	ReviewedBy       string             `json:"reviewed_by,omitempty"`
	CreatedAt        time.Time          `json:"created_at"`
}

// Campaign (reconciliation) states (§7).
const (
	RecQueued      = "QUEUED"
	RecAligning    = "ALIGNING"
	RecMatching    = "MATCHING"
	RecReconciling = "RECONCILING"
	RecGraphing    = "GRAPHING"
	RecCompleted   = "COMPLETED"
	RecFailed      = "FAILED"
	RecCancelled   = "CANCELLED"
)

type Reconciliation struct {
	ID                string            `json:"id"`
	ProjectID         string            `json:"project_id"`
	State             string            `json:"state"`
	RuleSetID         string            `json:"ruleset_id"`
	RuleVersion       int               `json:"rule_version"`
	RuleHash          string            `json:"rule_hash"`
	CrosswalkRevision int               `json:"crosswalk_revision"`
	Cutoff            string            `json:"cutoff"`
	KnownAt           string            `json:"known_at,omitempty"` // knowledge time (ADR-0004): only what was recorded by then is used
	Sources           []string          `json:"sources"`
	Completeness      map[string]any    `json:"completeness"`
	Summary           json.RawMessage   `json:"summary,omitempty"`
	Matching          json.RawMessage   `json:"matching,omitempty"`
	Digest            string            `json:"digest,omitempty"`
	EventCount        int               `json:"event_count"`
	EntityCount       int               `json:"entity_count"`
	ScheduleID        string            `json:"schedule_id,omitempty"`
	JobID             string            `json:"job_id"`
	Error             string            `json:"error,omitempty"`
	CreatedBy         string            `json:"created_by"`
	CreatedAt         time.Time         `json:"created_at"`
	FinishedAt        *time.Time        `json:"finished_at,omitempty"`
	Parameters        map[string]string `json:"parameters,omitempty"`
	// FindingScope is the finding chain scope of the run: the rule set name for a live run,
	// "<name>@<cutoff>" for a historical run (a cutoff before a completed live run of the
	// same rule set), so a historical run never revises newer findings.
	FindingScope string `json:"finding_scope,omitempty"`
	// Frozen inputs (a case of this run is rebuilt from exactly these, never from the
	// current ledger): the ledger high-water sequence streamed to the engine, the digest of
	// the streamed events, and the CAS digest of the snapshot-absent keys passed with them.
	// CrosswalkRevision, RuleSetID and Completeness complete the set.
	LedgerSeq              int64  `json:"ledger_seq,omitempty"`
	EventsDigest           string `json:"events_digest,omitempty"`
	SnapshotAbsentArtifact string `json:"snapshot_absent_artifact,omitempty"`
	// QuarantinedArtifact is the CAS digest of the identities of open quarantined records
	// passed to the engine (an entity with one has an unknown state in that source).
	QuarantinedArtifact string `json:"quarantined_artifact,omitempty"`
	// ResultDigest is the engine's evaluation digest (independent of history and revision
	// numbers); LineageDigest covers the emitted finding ids and supersedes links;
	// PreviousDigest the earlier findings passed in.
	ResultDigest   string `json:"result_digest,omitempty"`
	LineageDigest  string `json:"lineage_digest,omitempty"`
	PreviousDigest string `json:"previous_digest,omitempty"`
	// ResumedFrom is the failed or cancelled reconciliation this run resumes (same rule set,
	// cutoff and pinned knowledge time, submitted as a new job).
	ResumedFrom string `json:"resumed_from,omitempty"`
	// Review is a human sign-off of a completed run's result (accept or reject), made by a
	// reviewer other than the run's creator unless the project allows self-approval.
	Review        string     `json:"review,omitempty"`
	ReviewedBy    string     `json:"reviewed_by,omitempty"`
	ReviewedAt    *time.Time `json:"reviewed_at,omitempty"`
	ReviewComment string     `json:"review_comment,omitempty"`
	ReviewSelf    bool       `json:"review_self_approved,omitempty"`
}

// FindingRecord is one finding revision (a chain node). Its identity and Finding (the body
// first reported) are immutable; Superseded/SupersededBy, Review and the Last*/Latest
// fields track the chain's later history. What a reconciliation reported is kept in
// FindingOccurrence records, which are never rewritten.
type FindingRecord struct {
	ID               string          `json:"id"`
	ProjectID        string          `json:"project_id"`
	ReconciliationID string          `json:"reconciliation_id"`
	Category         string          `json:"category"`
	Status           string          `json:"status"`
	LogicalID        string          `json:"logical_id"`
	EntityType       string          `json:"entity_type"`
	RuleID           string          `json:"rule_id"`
	RuleVersion      int             `json:"rule_version"`
	Revision         int             `json:"revision"`
	Signature        string          `json:"signature"`
	Severity         string          `json:"severity"`
	Superseded       bool            `json:"superseded"`
	SupersededBy     string          `json:"superseded_by,omitempty"`
	Review           string          `json:"review,omitempty"`
	ReviewedBy       string          `json:"reviewed_by,omitempty"`
	Finding          json.RawMessage `json:"finding"`
	CreatedAt        time.Time       `json:"created_at"`
	// Scope is the finding chain scope; Cutoff the cutoff it was first reported at; Sources
	// the sources the rule reads and the evidence comes from.
	Scope   string   `json:"scope,omitempty"`
	Cutoff  string   `json:"cutoff,omitempty"`
	Sources []string `json:"sources,omitempty"`
	// Latest is the body of the most recent report of this revision (it carries the
	// occurrence list the next run continues from); LastReconciliationID that report.
	Latest               json.RawMessage `json:"latest,omitempty"`
	LastReconciliationID string          `json:"last_reconciliation_id,omitempty"`
}

// FindingOccurrence is what one reconciliation reported for one finding revision. It is
// written once per run and never changed: listing a reconciliation's findings reads these.
type FindingOccurrence struct {
	ID               string          `json:"id"`
	ProjectID        string          `json:"project_id"`
	ReconciliationID string          `json:"reconciliation_id"`
	FindingID        string          `json:"finding_id"`
	Scope            string          `json:"scope,omitempty"`
	Category         string          `json:"category"`
	Status           string          `json:"status"`
	LogicalID        string          `json:"logical_id"`
	EntityType       string          `json:"entity_type"`
	RuleID           string          `json:"rule_id"`
	RuleVersion      int             `json:"rule_version"`
	Revision         int             `json:"revision"`
	Signature        string          `json:"signature"`
	Severity         string          `json:"severity"`
	Cutoff           string          `json:"cutoff"`
	Sources          []string        `json:"sources,omitempty"`
	Finding          json.RawMessage `json:"finding"`
	CreatedAt        time.Time       `json:"created_at"`
}

type Investigation struct {
	ID         string          `json:"id"`
	ProjectID  string          `json:"project_id"`
	FindingID  string          `json:"finding_id"`
	Graph      json.RawMessage `json:"graph"`
	Timeline   json.RawMessage `json:"timeline"`
	Hypotheses json.RawMessage `json:"hypotheses"`
	RejectedAI json.RawMessage `json:"rejected_ai,omitempty"`
	Impact     json.RawMessage `json:"impact"`
	// Divergence is the candidate divergence point of the finding (earliest violated state or
	// missing expected event within the comparable window); absent on older investigations.
	Divergence json.RawMessage `json:"divergence,omitempty"`
	AIUsed     bool            `json:"ai_used"`
	CreatedAt  time.Time       `json:"created_at"`
}

// Plan verdicts (§7).
const (
	VerdictModelOnly    = "MODEL_ONLY"
	VerdictLabVerified  = "LAB_VERIFIED"
	VerdictFailed       = "FAILED"
	VerdictUnknown      = "UNKNOWN"
	VerdictPolicyDenied = "POLICY_DENIED"
	VerdictNeedsReview  = "NEEDS_REVIEW"
)

type RecoveryPlan struct {
	ID               string   `json:"id"`
	ProjectID        string   `json:"project_id"`
	FindingIDs       []string `json:"finding_ids"`
	CaseDigest       string   `json:"case_digest"`
	PreconditionHash string   `json:"precondition_hash"`
	// EvidenceHash fingerprints the current evidence the plan rests on at plan time: the
	// case rebuilt from the current ledger, snapshot membership and crosswalk, the source
	// specs, unresolved gaps of those sources and the finding's state. A rehearsal compares
	// it again and marks the plan STALE when it changed.
	EvidenceHash string          `json:"evidence_hash,omitempty"`
	Candidates   json.RawMessage `json:"candidates"`
	Rejected     json.RawMessage `json:"rejected"`
	Selected     string          `json:"selected"`
	Verdict      string          `json:"verdict"`
	ModelResult  json.RawMessage `json:"model_result,omitempty"`
	State        string          `json:"state"`
	ApprovedBy   string          `json:"approved_by,omitempty"`
	ApprovalID   string          `json:"approval_id,omitempty"`
	ExpiresAt    time.Time       `json:"expires_at"`
	CreatedBy    string          `json:"created_by"`
	CreatedAt    time.Time       `json:"created_at"`
	LiveWarning  string          `json:"live_state_warning"`
	// ManualProposals are manual-correction proposals for a reviewer: never executable.
	ManualProposals json.RawMessage `json:"manual_proposals,omitempty"`
	// Cancellation of the plan (state CANCELLED, terminal): who, when and why.
	CancelledBy  string     `json:"cancelled_by,omitempty"`
	CancelledAt  *time.Time `json:"cancelled_at,omitempty"`
	CancelReason string     `json:"cancel_reason,omitempty"`
}

type LabTrial struct {
	ID           string          `json:"id"`
	ProjectID    string          `json:"project_id"`
	PlanID       string          `json:"plan_id"`
	CandidateID  string          `json:"candidate_id"`
	Profile      string          `json:"profile"`
	Mode         string          `json:"mode"`
	Verdict      string          `json:"verdict"`
	Checks       json.RawMessage `json:"checks"`
	Observations json.RawMessage `json:"observations"`
	Effects      json.RawMessage `json:"effects"`
	Seed         int64           `json:"seed"`
	JobID        string          `json:"job_id"`
	StartedAt    time.Time       `json:"started_at"`
	FinishedAt   *time.Time      `json:"finished_at,omitempty"`
	Note         string          `json:"note"`
	// Artifact is the CAS digest (sanitized class) of the trial evidence: the oracle input
	// with every lab state, so the verdict can be re-derived offline.
	Artifact     string          `json:"artifact,omitempty"`
	Environment  json.RawMessage `json:"environment,omitempty"`
	StateDigests json.RawMessage `json:"state_digests,omitempty"`
	EffectDiff   json.RawMessage `json:"effect_diff,omitempty"`
	// LabTargets maps the synthetic lab ids of the targets to their logical ids.
	LabTargets map[string]string `json:"lab_targets,omitempty"`
}

// Experiment is a controlled cause-injection lab trial for one hypothesis of a finding. A
// reproduced experiment supports the hypothesis for its lab profile and fixture version only;
// it is never a claim about what happened historically (SF-FR-22).
type Experiment struct {
	ID               string          `json:"id"`
	ProjectID        string          `json:"project_id"`
	FindingID        string          `json:"finding_id"`
	FindingSignature string          `json:"finding_signature"`
	HypothesisKind   string          `json:"hypothesis_kind"`
	Fault            string          `json:"fault"`
	Profile          string          `json:"profile"`
	FixtureVersion   string          `json:"fixture_version"`
	Status           string          `json:"status"` // COMPLETED | ERROR
	Reproduced       bool            `json:"reproduced"`
	Checks           json.RawMessage `json:"checks,omitempty"`
	Environment      json.RawMessage `json:"environment,omitempty"`
	StateDigests     json.RawMessage `json:"state_digests,omitempty"`
	Artifact         string          `json:"artifact,omitempty"`
	ApprovalID       string          `json:"approval_id"`
	JobID            string          `json:"job_id"`
	Note             string          `json:"note"`
	CreatedBy        string          `json:"created_by"`
	StartedAt        time.Time       `json:"started_at"`
	FinishedAt       *time.Time      `json:"finished_at,omitempty"`
}

// ValidatedPlan is the plan manifest (spec §7): versions, alternatives, action graph, effect
// diff, lab evidence, risks and the read-only validation recipe. It never claims a globally
// minimal correction or that a source changed (schemas/plan/validated-plan.v1.schema.json).
type ValidatedPlan struct {
	Schema            string            `json:"schema"`
	PlanID            string            `json:"plan_id"`
	ProjectID         string            `json:"project_id"`
	FindingIDs        []string          `json:"finding_ids"`
	FindingSignatures []string          `json:"finding_signatures"`
	CaseDigest        string            `json:"case_digest"`
	PreconditionHash  string            `json:"precondition_hash"`
	Verdict           string            `json:"verdict"`
	State             string            `json:"state"`
	Versions          map[string]any    `json:"versions"`
	Candidates        json.RawMessage   `json:"candidates"`
	Rejected          json.RawMessage   `json:"rejected"`
	ManualProposals   json.RawMessage   `json:"manual_proposals,omitempty"`
	Selected          string            `json:"selected"`
	ActionGraph       []map[string]any  `json:"action_graph"`
	EffectDiff        json.RawMessage   `json:"effect_diff"`
	Trial             map[string]any    `json:"trial,omitempty"`
	Checks            map[string]any    `json:"checks"`
	Limits            json.RawMessage   `json:"limits,omitempty"`
	Rollback          json.RawMessage   `json:"rollback,omitempty"`
	Risks             []string          `json:"risks"`
	EvidenceDigests   map[string]string `json:"evidence_digests"`
	ValidationRecipe  map[string]any    `json:"validation_recipe"`
	Claims            []string          `json:"claims"`
	LiveWarning       string            `json:"live_state_warning"`
	GeneratedAt       time.Time         `json:"generated_at"`
}

type VerificationResult struct {
	ID             string          `json:"id"`
	ProjectID      string          `json:"project_id"`
	PlanID         string          `json:"plan_id"`
	Status         string          `json:"status"`
	Details        json.RawMessage `json:"details"`
	SnapshotDigest string          `json:"snapshot_digest"`
	// SourceBatches maps each source of the plan to the ingest batch (snapshot) the
	// verification read: the fresh re-read, or the latest batch taken after the plan.
	SourceBatches map[string]string `json:"source_batches,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	Note          string            `json:"note"`
	// Reason refines PARTIAL/UNKNOWN: STILL_MISMATCHED, INCONCLUSIVE, NOT_EVALUATED or
	// UNAFFECTED_REGRESSION. Changes records each target field before (plan time) and after
	// (fresh read); Unaffected re-checks the other invariants of the case entities.
	Reason     string          `json:"reason,omitempty"`
	Changes    json.RawMessage `json:"changes,omitempty"`
	Unaffected json.RawMessage `json:"unaffected,omitempty"`
}

type Bundle struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	CaseID      string    `json:"case_id"`
	PlanID      string    `json:"plan_id,omitempty"`
	ArtifactRef string    `json:"artifact_ref"`
	Bytes       int       `json:"bytes"`
	Signer      string    `json:"signer"`
	ReplayMode  string    `json:"replay_mode"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type Approval struct {
	ID          string    `json:"id"`
	ProjectID   string    `json:"project_id"`
	SubjectKind string    `json:"subject_kind"`
	SubjectID   string    `json:"subject_id"`
	InputHash   string    `json:"input_hash"`
	Reviewer    string    `json:"reviewer"`
	Decision    string    `json:"decision"`
	Scope       string    `json:"scope"`
	Comment     string    `json:"comment,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
	// PolicyVersion and PolicyHash identify the project policy in force when the decision
	// was made; an approval made under another policy is stale.
	PolicyVersion int    `json:"policy_version"`
	PolicyHash    string `json:"policy_hash,omitempty"`
}

type Schedule struct {
	ID              string     `json:"id"`
	ProjectID       string     `json:"project_id"`
	RuleSetID       string     `json:"ruleset_id"`
	IntervalSeconds int        `json:"interval_seconds"`
	BudgetRuns      int        `json:"budget_runs"`
	RunsUsed        int        `json:"runs_used"`
	Approved        bool       `json:"approved"`
	ApprovedBy      string     `json:"approved_by,omitempty"`
	Revoked         bool       `json:"revoked"`
	NextRun         time.Time  `json:"next_run"`
	LastRun         *time.Time `json:"last_run,omitempty"`
	Signature       string     `json:"signature"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
	AlertWebhook    string     `json:"alert_webhook,omitempty"`
	// Policy the approval was made under (version and hash of the project policy).
	PolicyVersion int    `json:"policy_version,omitempty"`
	PolicyHash    string `json:"policy_hash,omitempty"`
	// RuleHash pins the approved rule set content: a schedule never runs rules that changed
	// after its approval (part of the keyed signature).
	RuleHash string `json:"rule_hash,omitempty"`
	// RunAs is the scoped service principal runs execute as (svc:schedule:<id>): project-bound,
	// reconcile scope only, holding no source credentials.
	RunAs      string     `json:"run_as,omitempty"`
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
	RevokedBy  string     `json:"revoked_by,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	// Suspended stops a schedule until it is approved again (a source it reads was revoked).
	Suspended       bool       `json:"suspended,omitempty"`
	SuspendedReason string     `json:"suspended_reason,omitempty"`
	SuspendedAt     *time.Time `json:"suspended_at,omitempty"`
}

// Schedule alert statuses and severities (S10). An alert is a sanitized, pull-based record:
// counts, rule ids/versions and a coverage summary, never business keys or values.
const (
	AlertCompleted = "completed"
	AlertFailed    = "failed"
	AlertCancelled = "cancelled"
	AlertSkipped   = "skipped"
	AlertSuspended = "suspended"

	SeverityInfo     = "info"
	SeverityWarning  = "warning"
	SeverityCritical = "critical"
)

type AlertRule struct {
	ID       string `json:"id"`
	Version  int    `json:"version"`
	Findings int    `json:"findings"`
}

type AlertSourceCoverage struct {
	Source string `json:"source"`
	Status string `json:"status"`
}

type AlertCoverage struct {
	SourcesTotal    int                   `json:"sources_total"`
	SourcesComplete int                   `json:"sources_complete"`
	Incomplete      []AlertSourceCoverage `json:"incomplete"`
	OpenGaps        int                   `json:"open_gaps"`
}

// ScheduleAlert is one sanitized result of a scheduled run. IDs are gapless per project
// (alr_<seq>) so pollers and the SSE stream resume from a cursor without missing alerts.
type ScheduleAlert struct {
	ID               string         `json:"id"`
	Seq              int64          `json:"seq"`
	ProjectID        string         `json:"project_id"`
	ScheduleID       string         `json:"schedule_id"`
	Status           string         `json:"status"`
	Severity         string         `json:"severity"`
	Reason           string         `json:"reason,omitempty"`
	ErrorCode        string         `json:"error_code,omitempty"`
	JobID            string         `json:"job_id,omitempty"`
	ReconciliationID string         `json:"reconciliation_id,omitempty"`
	RuleSetID        string         `json:"ruleset_id"`
	RuleVersion      int            `json:"rule_version,omitempty"`
	RuleHash         string         `json:"rule_hash,omitempty"`
	Rules            []AlertRule    `json:"rules"`
	ByCategory       map[string]int `json:"by_category"`
	Coverage         AlertCoverage  `json:"coverage"`
	Cutoff           string         `json:"cutoff,omitempty"`
	Digest           string         `json:"digest,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
}

// Job states are separate from verdicts (§17.1).
const (
	JobQueued    = "QUEUED"
	JobRunning   = "RUNNING"
	JobSucceeded = "SUCCEEDED"
	JobFailed    = "FAILED"
	JobCancelled = "CANCELLED"
	JobBlocked   = "BLOCKED"
)

type Job struct {
	ID              string          `json:"id"`
	ProjectID       string          `json:"project_id"`
	Kind            string          `json:"kind"`
	Pool            string          `json:"pool,omitempty"` // worker pool ("core", "lab"), fixed at submission
	State           string          `json:"state"`
	IdempotencyKey  string          `json:"idempotency_key,omitempty"`
	InputHash       string          `json:"input_hash"`
	Input           json.RawMessage `json:"input"`
	Result          json.RawMessage `json:"result,omitempty"`
	Error           string          `json:"error,omitempty"`
	ErrorCode       string          `json:"error_code,omitempty"`
	Attempts        int             `json:"attempts"`
	LeaseOwner      string          `json:"lease_owner,omitempty"`
	LeaseExpires    *time.Time      `json:"lease_expires,omitempty"`
	CancelRequested bool            `json:"cancel_requested"`
	CreatedBy       string          `json:"created_by"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
	Events          []JobEvent      `json:"events,omitempty"`
	// Traceparent (W3C) and RequestID of the submitting request: the worker continues that
	// trace, so CLI, API, worker, engine and lab spans and logs correlate (SF-FR-34).
	Traceparent string `json:"traceparent,omitempty"`
	RequestID   string `json:"request_id,omitempty"`
}

type JobEvent struct {
	Seq     int       `json:"seq"`
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Message string    `json:"message"`
}

type AuditEvent struct {
	Seq       int64           `json:"seq"`
	ProjectID string          `json:"project_id"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	Object    string          `json:"object"`
	Detail    json.RawMessage `json:"detail,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
	Time      time.Time       `json:"time"`
	PrevHash  string          `json:"prev_hash"`
	Hash      string          `json:"hash"`
	// DetailDigest commits the hash to the canonical detail (events written since audit
	// retention): the detail can later be redacted while the chain still verifies.
	DetailDigest string `json:"detail_digest,omitempty"`
	// Redacted marks an event whose detail was removed by retention (not part of the hash).
	Redacted bool `json:"redacted,omitempty"`
}

type Artifact struct {
	ID             string    `json:"id"`
	ProjectID      string    `json:"project_id"`
	Digest         string    `json:"digest"`
	Classification string    `json:"classification"`
	Bytes          int       `json:"bytes"`
	Kind           string    `json:"kind"`
	ExpiresAt      time.Time `json:"expires_at"`
	CreatedAt      time.Time `json:"created_at"`
}

type APIToken struct {
	ID        string    `json:"id"`
	Subject   string    `json:"subject"`
	Hash      string    `json:"hash"`
	Scopes    []string  `json:"scopes"`
	Projects  []string  `json:"projects,omitempty"`
	ExpiresAt time.Time `json:"expires_at"`
	Revoked   bool      `json:"revoked"`
	CreatedAt time.Time `json:"created_at"`
	// Kind is "" for a bearer API token and "session" for a browser session (cookie only).
	Kind string `json:"kind,omitempty"`
	// ParentID is the caller's token a self-minted (narrowed) token or session was minted
	// with; revoking a token revokes its children.
	ParentID string `json:"parent_id,omitempty"`
	// IssuedWith is the administrator token that issued this token for another subject (not a
	// revocation parent: rotating the administrator's token keeps provisioned tokens; the
	// access-revocation runbook revokes them by this field when that token leaked).
	IssuedWith string `json:"issued_with,omitempty"`
	// Sources restricts the token to these source ids (connector-scoped service principal).
	Sources []string `json:"sources,omitempty"`
	// Origin records how the minting principal authenticated (token | oidc | session).
	Origin string `json:"origin,omitempty"`
	// Impersonation marks a break-glass token a global administrator issued for a human
	// subject that holds project memberships; Reason is the stated reason.
	Impersonation bool       `json:"impersonation,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	RevokedBy     string     `json:"revoked_by,omitempty"`
}

// ProjectPolicy is the versioned, hashed policy of one project (spec §7 policies/version/hash).
// Only an owner changes it; approvals record the version and hash in force.
type ProjectPolicy struct {
	ProjectID string `json:"project_id"`
	// Version is 0 for the implicit default policy and increments on every change.
	Version int    `json:"version"`
	Hash    string `json:"hash"`
	// AllowSelfApproval lets an author approve their own rules, plans and schedules, and only
	// where the deployment permits it (local personal mode or SF_ALLOW_SELF_APPROVAL).
	AllowSelfApproval bool `json:"allow_self_approval"`
	// ExportAllowed permits signed case-bundle exports (still behind an export approval).
	ExportAllowed bool `json:"export_allowed"`
	// RoleOverrides replaces a role's actions with a subset of the role's bounds.
	RoleOverrides map[Role][]string `json:"role_overrides,omitempty"`
	PreviousHash  string            `json:"previous_hash,omitempty"`
	UpdatedBy     string            `json:"updated_by,omitempty"`
	UpdatedAt     time.Time         `json:"updated_at,omitzero"`
}

type PluginManifest struct {
	Name              string   `json:"name"`
	Version           string   `json:"version"`
	Kind              string   `json:"kind"`
	Digest            string   `json:"digest"`
	License           string   `json:"license"`
	Capabilities      []string `json:"capabilities"`
	Entrypoint        string   `json:"entrypoint"`
	Contract          string   `json:"contract"`
	TimeoutMs         int      `json:"timeout_ms"`
	Approved          bool     `json:"approved"`
	ApprovedBy        string   `json:"approved_by,omitempty"`
	ConformanceDigest string   `json:"conformance_digest,omitempty"`
	// Protocol is the host protocol the plugin speaks (sf-plugin/1).
	Protocol string `json:"protocol,omitempty"`
	// EntityTypes (transform) and Actions (lab-adapter) declare what the plugin handles;
	// anything else must be refused by the plugin (contract suite: denied).
	EntityTypes []string     `json:"entity_types,omitempty"`
	Actions     []string     `json:"actions,omitempty"`
	Limits      PluginLimits `json:"limits"`
	// Projects optionally restricts which projects may reference the plugin.
	Projects     []string   `json:"projects,omitempty"`
	RegisteredBy string     `json:"registered_by,omitempty"`
	RegisteredAt *time.Time `json:"registered_at,omitempty"`
	ApprovedAt   *time.Time `json:"approved_at,omitempty"`
	Revoked      bool       `json:"revoked,omitempty"`
	RevokedBy    string     `json:"revoked_by,omitempty"`
	RevokedAt    *time.Time `json:"revoked_at,omitempty"`
}

// PluginLimits are the per-run quotas the sandbox enforces (0 = host default).
type PluginLimits struct {
	CPUMs       int   `json:"cpu_ms,omitempty"`
	MemoryMB    int   `json:"memory_mb,omitempty"`
	OutputBytes int64 `json:"output_bytes,omitempty"`
	MaxRetries  int   `json:"max_retries,omitempty"`
}

// PluginConformance is a stored contract-suite run. Approval accepts only the Digest of a
// passing run that the suite produced for the plugin's pinned artifact.
type PluginConformance struct {
	ID             string                  `json:"id"`
	PluginID       string                  `json:"plugin_id"`
	Suite          string                  `json:"suite"`
	ArtifactDigest string                  `json:"artifact_digest"`
	FixturesDigest string                  `json:"fixtures_digest"`
	Runner         string                  `json:"runner"`
	Cases          []PluginConformanceCase `json:"cases"`
	Passed         bool                    `json:"passed"`
	Digest         string                  `json:"digest"`
	RunBy          string                  `json:"run_by"`
	StartedAt      time.Time               `json:"started_at"`
	FinishedAt     time.Time               `json:"finished_at"`
}

type PluginConformanceCase struct {
	Name           string `json:"name"`
	Passed         bool   `json:"passed"`
	Detail         string `json:"detail,omitempty"`
	EvidenceDigest string `json:"evidence_digest,omitempty"`
}

// SourceTransform names the approved transform plugin a source applies to its records before
// normalization; the digest pins the artifact (part of the source spec hash).
type SourceTransform struct {
	Plugin string `json:"plugin"`
	Digest string `json:"digest"`
}
