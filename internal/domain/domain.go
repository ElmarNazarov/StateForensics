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

// Retention is per-project. AuditDays is recorded but not enforced: audit events form one
// hash chain across all projects and are kept indefinitely, since deleting entries would
// break chain verification.
type Retention struct {
	SanitizedDays int  `json:"sanitized_days"`
	RawDays       int  `json:"raw_days"`
	AuditDays     int  `json:"audit_days"`
	LegalHold     bool `json:"legal_hold"`
}

// DefaultRetention follows §17.3: 30d sanitized, 7d raw quarantine, 90d audit.
func DefaultRetention() Retention { return Retention{SanitizedDays: 30, RawDays: 7, AuditDays: 90} }

type Project struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	Retention Retention `json:"retention"`
	// Salt for key tokenization; never returned by the API.
	Salt       string `json:"salt,omitempty"`
	AIEnabled  bool   `json:"ai_enabled"`
	AIProvider string `json:"ai_provider"`
}

type Membership struct {
	ProjectID string    `json:"project_id"`
	Subject   string    `json:"subject"`
	Role      Role      `json:"role"`
	Scopes    []string  `json:"scopes,omitempty"`
	CreatedAt time.Time `json:"created_at"`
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

type FieldDef struct {
	Type       string   `json:"type"`
	Unit       string   `json:"unit,omitempty"`
	Scale      *int     `json:"scale,omitempty"`
	Source     string   `json:"source,omitempty"`
	NullTokens []string `json:"nullTokens,omitempty"`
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
}

type SourceScope struct {
	Tables        []string `json:"tables,omitempty"`
	EntitySets    []string `json:"entitySets,omitempty"`
	Topics        []string `json:"topics,omitempty"`
	Queue         string   `json:"queue,omitempty"`
	ConsumerGroup string   `json:"consumerGroup,omitempty"`
	EntityType    string   `json:"entityType,omitempty"`
}

type Limits struct {
	MaxBytes   int64 `json:"maxBytes,omitempty"`
	MaxRows    int   `json:"maxRows,omitempty"`
	MaxColumns int   `json:"maxColumns,omitempty"`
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
	// Auth selects how REST/OData adapters authenticate with the secret (default: bearer).
	Auth *HTTPAuth `json:"auth,omitempty"`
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
	SpecHash       string     `json:"spec_hash"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	LastError      string     `json:"last_error,omitempty"`
	Watermark      string     `json:"watermark,omitempty"`
	Completeness   string     `json:"completeness"`
	Revoked        bool       `json:"revoked"`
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
	// legacy_retention, quarantine or ledger_conflict (empty: derived from the reason).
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
	RawRef    string          `json:"raw_ref,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	ExpiresAt time.Time       `json:"expires_at"`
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
}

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
	ID               string          `json:"id"`
	ProjectID        string          `json:"project_id"`
	FindingIDs       []string        `json:"finding_ids"`
	CaseDigest       string          `json:"case_digest"`
	PreconditionHash string          `json:"precondition_hash"`
	Candidates       json.RawMessage `json:"candidates"`
	Rejected         json.RawMessage `json:"rejected"`
	Selected         string          `json:"selected"`
	Verdict          string          `json:"verdict"`
	ModelResult      json.RawMessage `json:"model_result,omitempty"`
	State            string          `json:"state"`
	ApprovedBy       string          `json:"approved_by,omitempty"`
	ApprovalID       string          `json:"approval_id,omitempty"`
	ExpiresAt        time.Time       `json:"expires_at"`
	CreatedBy        string          `json:"created_by"`
	CreatedAt        time.Time       `json:"created_at"`
	LiveWarning      string          `json:"live_state_warning"`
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
}
