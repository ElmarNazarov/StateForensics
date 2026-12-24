package telemetry

import (
	"regexp"

	"github.com/prometheus/client_golang/prometheus"
)

// LabelRule bounds the values one metric label may take. A label is either a platform id
// (project, source: opaque generated ids, never business keys) or a bounded enum. Values
// outside the rule are replaced ("other" for enums, "invalid" for ids), so a business key
// can never become a label value, whatever a caller passes (§11: no business key in labels).
type LabelRule struct {
	Name    string
	Values  []string
	Pattern *regexp.Regexp
}

// Sanitize maps v onto the rule's bounded value set.
func (r LabelRule) Sanitize(v string) string {
	if r.Pattern != nil {
		if r.Pattern.MatchString(v) {
			return v
		}
		return "invalid"
	}
	for _, a := range r.Values {
		if a == v {
			return v
		}
	}
	return "other"
}

// Bounded reports whether the rule has a finite value set or a bounded id pattern.
func (r LabelRule) Bounded() bool { return r.Pattern != nil || len(r.Values) > 0 }

var (
	// ProjectLabel holds a generated project id (prj_<ulid>).
	ProjectLabel = LabelRule{Name: "project", Pattern: regexp.MustCompile(`^prj_[0-9a-z]{26}$`)}
	// SourceLabel holds a generated source id (src_<ulid>), never the operator's source name.
	SourceLabel = LabelRule{Name: "source", Pattern: regexp.MustCompile(`^src_[0-9a-z]{26}$`)}
	// RouteLabel holds a router pattern (/v1/projects/{project}/…) or "unmatched", never a raw path.
	RouteLabel = LabelRule{Name: "route", Pattern: regexp.MustCompile(`^(unmatched|/|(/(v1|[a-z][a-z-]*|\{[a-z]+\}|\*))+/?)$`)}
)

func enum(name string, values ...string) LabelRule { return LabelRule{Name: name, Values: values} }

// Bounded value sets. Tests in internal/service check they cover the service's own enums.
var (
	JobKinds      = []string{"ingest", "reconcile", "rehearse", "experiment"}
	Pools         = []string{"core", "lab"}
	JobStates     = []string{"QUEUED", "RUNNING", "SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"}
	ErrorCodes    = []string{"none", "INVALID_INPUT", "POLICY_DENIED", "APPROVAL_REQUIRED", "CONFLICT", "RESOURCE_LIMIT", "UNSUPPORTED", "INCONCLUSIVE", "INTERNAL_ERROR", "NOT_FOUND", "UNAUTHENTICATED"}
	SourceStates  = []string{"CREATED", "VALIDATING", "SNAPSHOTTING", "STREAMING", "PAUSED", "GAP_DETECTED", "QUARANTINED", "STOPPING", "STOPPED", "FAILED"}
	Categories    = []string{"MATCHED", "PENDING_WINDOW", "CONFIRMED_MISMATCH", "POSSIBLE_MISMATCH", "AMBIGUOUS_IDENTITY", "SOURCE_GAP", "EXPECTED_DIFFERENCE", "UNKNOWN_RULE", "INFRA_ERROR"}
	Verdicts      = []string{"MODEL_ONLY", "LAB_VERIFIED", "FAILED", "UNKNOWN", "POLICY_DENIED", "NEEDS_REVIEW"}
	Completeness  = []string{"declared-complete", "snapshot-boundary", "watermark", "offset-watermark", "partial", "gap", "unknown"}
	CASClasses    = []string{"sanitized", "restricted", "bundles"}
	AIProviders   = []string{"off", "local", "openai", "anthropic"}
	PurgedObjects = []string{"quarantine", "artifacts", "events", "webhook_nonces"}
	// IngestQuotas are the per-project ingest quotas (service.IngestQuotaNames).
	IngestQuotas = []string{"quarantine_records", "storage_bytes", "ingest_bytes"}
	// IngestKinds are the ways data enters a project's ledger.
	IngestKinds = []string{"pull", "push", "reprocess"}
	Components  = []string{"api", "worker", "connector", "cli", "mcp", "labsvc"}
)

// MetricType is the Prometheus metric type of a catalogue entry.
type MetricType int

const (
	Counter MetricType = iota
	Gauge
	Histogram
)

// MetricSpec is one catalogued metric. Every StateForensics metric is declared here, so the
// cardinality guard, the alert rules and the dashboard can be checked against one list.
type MetricSpec struct {
	Name    string
	Help    string
	Type    MetricType
	Labels  []LabelRule
	Buckets []float64
	// State marks gauges computed from the shared metadata store at scrape time.
	State bool
}

// Metric names.
const (
	MHTTPRequests          = "sf_http_requests_total"
	MHTTPSeconds           = "sf_http_request_seconds"
	MLoadShed              = "sf_load_shed_total"
	MIngestRecords         = "sf_ingest_records_total"
	MIngestBatches         = "sf_ingest_batches_total"
	MGapsDetected          = "sf_source_gaps_detected_total"
	MSourceLag             = "sf_source_freshness_lag_seconds"
	MSourceOpenGaps        = "sf_source_open_gaps"
	MSources               = "sf_sources"
	MFindings              = "sf_findings_total"
	MUnresolved            = "sf_unresolved_identities"
	MJobsSubmitted         = "sf_jobs_submitted_total"
	MJobsFinished          = "sf_jobs_finished_total"
	MJobSeconds            = "sf_job_duration_seconds"
	MJobCancellations      = "sf_job_cancellations_total"
	MJobLeaseExpired       = "sf_job_lease_expired_total"
	MJobLeaseRenewFailures = "sf_job_lease_renew_failures_total"
	MQuotaRefused          = "sf_quota_refused_total"
	MQuotaDeferred         = "sf_quota_deferred_total"
	MQuotaPoolUsage        = "sf_quota_pool_usage_ratio"
	MQuotaProjectUsage     = "sf_quota_project_usage_ratio"
	MIngestQuotaRefused    = "sf_ingest_quota_refused_total"
	MIngestBackpressure    = "sf_ingest_backpressure_total"
	MIngestQuotaUsage      = "sf_project_ingest_quota_usage_ratio"
	MOpenConfirmed         = "sf_open_confirmed_mismatches"
	MQueueDepth            = "sf_job_queue_depth"
	MQueueOldest           = "sf_job_queue_oldest_age_seconds"
	MLabRehearsals         = "sf_lab_rehearsals_total"
	MLabSeconds            = "sf_lab_rehearsal_seconds"
	MLabActions            = "sf_lab_actions_total"
	MLabVerdicts           = "sf_lab_verdicts_total"
	MModelCalls            = "sf_model_calls_total"
	MModelSeconds          = "sf_model_call_seconds"
	MModelTokens           = "sf_model_tokens_total"
	MRetentionPurged       = "sf_retention_purged_total"
	MCleanupFailures       = "sf_cleanup_failures_total"
	MArtifactBytes         = "sf_artifact_bytes_total"
	MDataDirFree           = "sf_data_dir_free_bytes"
	MDataDirCapacity       = "sf_data_dir_capacity_bytes"
	MBackupLastSuccess     = "sf_backup_last_success_timestamp_seconds"
	MClockSkew             = "sf_clock_skew_seconds"
	MScheduleRunsUsed      = "sf_schedule_runs_used"
	MScheduleRunsBudget    = "sf_schedule_runs_budget"
	MConnectorPolls        = "sf_connector_polls_total"
	MStateUp               = "sf_state_metrics_up"
	MBuildInfo             = "sf_build_info"
)

const (
	labEnvironment     = "lab"
	envLabelHelpSuffix = " environment is always \"lab\": lab results are never live recovery."
)

var (
	jobBuckets   = []float64{0.05, 0.25, 1, 5, 15, 60, 300, 900, 3600}
	labEnv       = enum("environment", labEnvironment)
	versionLabel = LabelRule{Name: "version", Pattern: regexp.MustCompile(`^v?[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}([-+][0-9a-z.]{1,20})?$`)}
	// ProfileLabel holds an operator-configured lab profile name (name@version).
	ProfileLabel = LabelRule{Name: "profile", Pattern: regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,40}@[0-9]{1,4}$`)}
)

// Catalog lists every metric the StateForensics processes export.
var Catalog = []MetricSpec{
	{Name: MHTTPRequests, Help: "HTTP requests by route pattern, method and status class.", Type: Counter, Labels: []LabelRule{RouteLabel,
		enum("method", "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"), enum("class", "1xx", "2xx", "3xx", "4xx", "5xx")}},
	{Name: MHTTPSeconds, Help: "HTTP latency by route pattern.", Type: Histogram, Labels: []LabelRule{RouteLabel}, Buckets: prometheus.DefBuckets},
	{Name: MLoadShed, Help: "Requests refused by a server-enforced resource limit (body size, time budget, quota).", Type: Counter, Labels: []LabelRule{RouteLabel,
		enum("status", "413", "429", "503", "504")}},
	{Name: MIngestRecords, Help: "Ingested source records by outcome.", Type: Counter, Labels: []LabelRule{ProjectLabel, SourceLabel,
		enum("outcome", "accepted", "quarantined", "duplicate", "conflict")}},
	{Name: MIngestBatches, Help: "Ingest batches by completeness of the read.", Type: Counter, Labels: []LabelRule{ProjectLabel, SourceLabel, enum("completeness", Completeness...)}},
	{Name: MGapsDetected, Help: "Source gaps (sequence, cursor or quarantine gaps) detected by ingestion.", Type: Counter, Labels: []LabelRule{ProjectLabel, SourceLabel}},
	{Name: MSourceLag, Help: "Seconds between now and the source's last committed watermark (freshness lag).", Type: Gauge, Labels: []LabelRule{ProjectLabel, SourceLabel}, State: true},
	{Name: MSourceOpenGaps, Help: "Unresolved gaps per source.", Type: Gauge, Labels: []LabelRule{ProjectLabel, SourceLabel}, State: true},
	{Name: MSources, Help: "Approved, unrevoked sources by lifecycle state.", Type: Gauge, Labels: []LabelRule{enum("state", SourceStates...)}, State: true},
	{Name: MFindings, Help: "Findings produced by reconciliations, by category (pending/confirmed rates).", Type: Counter, Labels: []LabelRule{ProjectLabel, enum("category", Categories...)}},
	{Name: MUnresolved, Help: "Match candidates awaiting identity review (unresolved identities).", Type: Gauge, Labels: []LabelRule{ProjectLabel}, State: true},
	{Name: MJobsSubmitted, Help: "Jobs submitted by kind.", Type: Counter, Labels: []LabelRule{enum("kind", JobKinds...)}},
	{Name: MJobsFinished, Help: "Jobs finished by kind, terminal state and error code.", Type: Counter, Labels: []LabelRule{enum("kind", JobKinds...),
		enum("state", JobStates...), enum("code", ErrorCodes...)}},
	{Name: MJobSeconds, Help: "Job execution time by kind and terminal state.", Type: Histogram, Labels: []LabelRule{enum("kind", JobKinds...), enum("state", JobStates...)}, Buckets: jobBuckets},
	{Name: MJobCancellations, Help: "Job cancellation requests by kind.", Type: Counter, Labels: []LabelRule{enum("kind", JobKinds...)}},
	{Name: MJobLeaseExpired, Help: "Job leases that expired (worker lost) and were reaped, by kind.", Type: Counter, Labels: []LabelRule{enum("kind", JobKinds...)}},
	{Name: MJobLeaseRenewFailures, Help: "Job lease renewals by the heartbeat that failed (store error) or found the lease held by another owner (lost), by kind.", Type: Counter, Labels: []LabelRule{enum("kind", JobKinds...), enum("reason", "error", "lost")}},
	{Name: MQuotaRefused, Help: "Job submissions refused by a quota (HTTP 429 RESOURCE_LIMIT), by quota.", Type: Counter, Labels: []LabelRule{enum("quota", "project_queued")}},
	{Name: MQuotaDeferred, Help: "Times a queued job was left queued because a running quota was full, by quota (counted per worker poll).", Type: Counter, Labels: []LabelRule{enum("quota", "pool_running", "project_running")}},
	{Name: MQuotaPoolUsage, Help: "Running jobs of a pool divided by its running quota (only for pools with a quota).", Type: Gauge, Labels: []LabelRule{enum("pool", Pools...)}, State: true},
	{Name: MQuotaProjectUsage, Help: "Running or queued jobs of a project divided by the per-project quota (only for configured quotas).", Type: Gauge, Labels: []LabelRule{ProjectLabel, enum("quota", "running", "queued")}, State: true},
	{Name: MIngestQuotaRefused, Help: "Ingest operations refused because a project ingest quota was reached (HTTP 429 RESOURCE_LIMIT; pull reads also record a quota gap), by project, quota and kind (pull, push, reprocess).", Type: Counter,
		Labels: []LabelRule{ProjectLabel, enum("quota", IngestQuotas...), enum("kind", IngestKinds...)}},
	{Name: MIngestBackpressure, Help: "Pull reads stopped at a page boundary because they reached a project ingest quota (partial read with a quota gap), by project and quota.", Type: Counter,
		Labels: []LabelRule{ProjectLabel, enum("quota", IngestQuotas...)}},
	{Name: MIngestQuotaUsage, Help: "Project usage of an ingest quota (open quarantined records, stored bytes, ingest bytes this period) divided by its limit (only for quotas with a limit).", Type: Gauge,
		Labels: []LabelRule{ProjectLabel, enum("quota", IngestQuotas...)}, State: true},
	{Name: MOpenConfirmed, Help: "Open CONFIRMED_MISMATCH findings per project (chain heads not superseded, not dispositioned false_positive or expected_difference): invariant drift when it rises.", Type: Gauge,
		Labels: []LabelRule{ProjectLabel}, State: true},
	{Name: MQueueDepth, Help: "Jobs queued or running.", Type: Gauge, Labels: []LabelRule{enum("state", "QUEUED", "RUNNING")}, State: true},
	{Name: MQueueOldest, Help: "Age in seconds of the oldest queued job (queue lag).", Type: Gauge, State: true},
	{Name: MLabRehearsals, Help: "Lab rehearsals by profile and outcome;" + envLabelHelpSuffix, Type: Counter, Labels: []LabelRule{ProfileLabel, enum("outcome", "ok", "error"), labEnv}},
	{Name: MLabSeconds, Help: "Lab rehearsal time;" + envLabelHelpSuffix, Type: Histogram, Labels: []LabelRule{ProfileLabel, labEnv}, Buckets: jobBuckets},
	{Name: MLabActions, Help: "Typed recovery actions sent to lab adapters;" + envLabelHelpSuffix, Type: Counter, Labels: []LabelRule{ProfileLabel, labEnv}},
	{Name: MLabVerdicts, Help: "Rehearsal verdicts (verified in lab, not live);" + envLabelHelpSuffix, Type: Counter, Labels: []LabelRule{enum("verdict", Verdicts...), labEnv}},
	{Name: MModelCalls, Help: "AI model calls by provider and outcome.", Type: Counter, Labels: []LabelRule{enum("provider", AIProviders...), enum("outcome", "ok", "error")}},
	{Name: MModelSeconds, Help: "AI model call time by provider.", Type: Histogram, Labels: []LabelRule{enum("provider", AIProviders...)}, Buckets: jobBuckets},
	{Name: MModelTokens, Help: "AI model tokens reported by the helper, by provider and direction.", Type: Counter, Labels: []LabelRule{enum("provider", AIProviders...), enum("direction", "input", "output")}},
	{Name: MRetentionPurged, Help: "Objects removed by retention, by kind.", Type: Counter, Labels: []LabelRule{enum("object", PurgedObjects...)}},
	{Name: MCleanupFailures, Help: "Failed cleanup operations (retention, CAS object removal).", Type: Counter, Labels: []LabelRule{enum("operation", "retention", "cas", "lab", "tmp")}},
	{Name: MArtifactBytes, Help: "Bytes of evidence artifacts written to the CAS, by classification.", Type: Counter, Labels: []LabelRule{enum("class", CASClasses...)}},
	{Name: MDataDirFree, Help: "Free bytes on the data directory's filesystem (this instance).", Type: Gauge, State: true},
	{Name: MDataDirCapacity, Help: "Capacity in bytes of the data directory's filesystem (this instance).", Type: Gauge, State: true},
	{Name: MBackupLastSuccess, Help: "Unix time of the last successful metadata backup.", Type: Gauge, State: true},
	{Name: MClockSkew, Help: "Database clock minus this instance's clock, in seconds.", Type: Gauge, State: true},
	{Name: MScheduleRunsUsed, Help: "Runs used by approved, unrevoked schedules (budget usage).", Type: Gauge, Labels: []LabelRule{ProjectLabel}, State: true},
	{Name: MScheduleRunsBudget, Help: "Run budget of approved, unrevoked schedules.", Type: Gauge, Labels: []LabelRule{ProjectLabel}, State: true},
	{Name: MConnectorPolls, Help: "Streaming source polls by the connector, by outcome.", Type: Counter, Labels: []LabelRule{enum("outcome", "submitted", "error")}},
	{Name: MStateUp, Help: "1 when the last refresh of store-derived gauges succeeded.", Type: Gauge, State: true},
	{Name: MBuildInfo, Help: "Build version of this process.", Type: Gauge, Labels: []LabelRule{versionLabel, enum("component", Components...)}},
}

// Spec returns the catalogue entry of a metric name.
func Spec(name string) (MetricSpec, bool) {
	for _, s := range Catalog {
		if s.Name == name {
			return s, true
		}
	}
	return MetricSpec{}, false
}

// Metrics holds the catalogued collectors of one process (nil-safe: a nil *Metrics records
// nothing, so library code and tests need no registry).
type Metrics struct {
	reg   *prometheus.Registry
	vecs  map[string]prometheus.Collector
	descs map[string]*prometheus.Desc
}

// NewMetrics builds every non-state metric of the catalogue on a fresh registry.
func NewMetrics() *Metrics {
	m := &Metrics{reg: prometheus.NewRegistry(), vecs: map[string]prometheus.Collector{}, descs: map[string]*prometheus.Desc{}}
	for _, s := range Catalog {
		names := labelNames(s.Labels)
		if s.State {
			m.descs[s.Name] = prometheus.NewDesc(s.Name, s.Help, names, nil)
			continue
		}
		var c prometheus.Collector
		switch s.Type {
		case Counter:
			c = prometheus.NewCounterVec(prometheus.CounterOpts{Name: s.Name, Help: s.Help}, names)
		case Gauge:
			c = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: s.Name, Help: s.Help}, names)
		case Histogram:
			c = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: s.Name, Help: s.Help, Buckets: s.Buckets}, names)
		}
		m.vecs[s.Name] = c
		m.reg.MustRegister(c)
	}
	return m
}

func labelNames(ls []LabelRule) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Name
	}
	return out
}

// Registry is the process registry; binaries add runtime collectors and serve it.
func (m *Metrics) Registry() *prometheus.Registry {
	if m == nil {
		return prometheus.NewRegistry()
	}
	return m.reg
}

// Register adds a collector (for example the store-derived state collector).
func (m *Metrics) Register(c prometheus.Collector) error {
	if m == nil {
		return nil
	}
	return m.reg.Register(c)
}

// sanitize maps label values onto the catalogue rules of name; ok is false for an unknown
// metric or a wrong number of values.
func sanitize(name string, values []string) ([]string, bool) {
	s, ok := Spec(name)
	if !ok || len(values) != len(s.Labels) {
		return nil, false
	}
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = s.Labels[i].Sanitize(v)
	}
	return out, true
}

// Add increments a catalogued counter by v.
func (m *Metrics) Add(name string, v float64, labels ...string) {
	if m == nil || v < 0 {
		return
	}
	lv, ok := sanitize(name, labels)
	if !ok {
		return
	}
	if c, ok := m.vecs[name].(*prometheus.CounterVec); ok {
		c.WithLabelValues(lv...).Add(v)
	}
}

// Inc increments a catalogued counter by one.
func (m *Metrics) Inc(name string, labels ...string) { m.Add(name, 1, labels...) }

// Set sets a catalogued (non-state) gauge.
func (m *Metrics) Set(name string, v float64, labels ...string) {
	if m == nil {
		return
	}
	lv, ok := sanitize(name, labels)
	if !ok {
		return
	}
	if g, ok := m.vecs[name].(*prometheus.GaugeVec); ok {
		g.WithLabelValues(lv...).Set(v)
	}
}

// Observe records a value in a catalogued histogram.
func (m *Metrics) Observe(name string, v float64, labels ...string) {
	if m == nil {
		return
	}
	lv, ok := sanitize(name, labels)
	if !ok {
		return
	}
	if h, ok := m.vecs[name].(*prometheus.HistogramVec); ok {
		h.WithLabelValues(lv...).Observe(v)
	}
}

// StateGauge builds a sample of a catalogued store-derived gauge for a collector's Collect.
func (m *Metrics) StateGauge(name string, v float64, labels ...string) (prometheus.Metric, bool) {
	if m == nil {
		return nil, false
	}
	d, ok := m.descs[name]
	if !ok {
		return nil, false
	}
	lv, ok := sanitize(name, labels)
	if !ok {
		return nil, false
	}
	g, err := prometheus.NewConstMetric(d, prometheus.GaugeValue, v, lv...)
	return g, err == nil
}
