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
	// Transform optionally maps raw records to canonical fields through an approved,
	// sandboxed transform plugin (SF-FR-37).
	Transform *SourceTransform `json:"transform,omitempty"`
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
