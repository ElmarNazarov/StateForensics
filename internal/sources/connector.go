// Package sources implements read-only source connectors (spec §2 support matrix, §6
// SourceConnector.Discover/ReadPage/OpenStream). Connectors never write to a source.
package sources

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// RawRecord mirrors the Rust `RawRecord` (strings only; typing happens in the engine).
type RawRecord struct {
	Source         string             `json:"source"`
	Partition      string             `json:"partition"`
	Offset         *string            `json:"offset,omitempty"`
	EventID        *string            `json:"event_id,omitempty"`
	Op             *string            `json:"op,omitempty"`
	EntityType     string             `json:"entity_type"`
	SchemaVersion  string             `json:"schema_version"`
	Fields         map[string]*string `json:"fields"`
	ObservedTime   string             `json:"observed_time"`
	EventTime      *string            `json:"event_time,omitempty"`
	CausationRef   *string            `json:"causation_ref,omitempty"`
	CorrelationRef *string            `json:"correlation_ref,omitempty"`
	TraceRef       *string            `json:"trace_ref,omitempty"`
	SpanRef        *string            `json:"span_ref,omitempty"`
	ParentSpanRef  *string            `json:"parent_span_ref,omitempty"`
	TransactionRef *string            `json:"transaction_ref,omitempty"`
	Classification string             `json:"classification"`
}

// Reject is a record that could not even be parsed into a RawRecord (malformed row, bad
// encoding, formula cell, oversize). It is quarantined by digest, never silently dropped.
type Reject struct {
	Index     int    `json:"index"`
	Reason    string `json:"reason"`
	RawDigest string `json:"raw_digest"`
	Partition string `json:"partition,omitempty"`
	Offset    string `json:"offset,omitempty"`
	// Raw is the rejected input (restricted: kept only in the quarantine raw buffer when the
	// project retains raw data, never in evidence or logs).
	Raw []byte `json:"-"`
}

type Page struct {
	Records      []RawRecord       `json:"records"`
	Rejects      []Reject          `json:"rejects"`
	Gaps         []domain.Gap      `json:"gaps"`
	Next         map[string]string `json:"next"` // partition → cursor
	Done         bool              `json:"done"`
	Boundary     map[string]string `json:"boundary,omitempty"`
	Completeness string            `json:"completeness"`
	Watermark    string            `json:"watermark,omitempty"`
	Method       string            `json:"method"`
	// Fresh marks the first page of a full snapshot read from its beginning (no resumed
	// cursor): a run that starts fresh and reaches Done saw the whole snapshot.
	Fresh bool `json:"fresh,omitempty"`
	// PartitionWatermarks (streams): every partition known at the start of the read, with
	// the read-start time when this read caught up with the end offset the partition had at
	// that start, or "" when it did not (ADR-0004).
	PartitionWatermarks map[string]string `json:"partition_watermarks,omitempty"`
}

type Discovery struct {
	Capabilities []string          `json:"capabilities"`
	Fields       []string          `json:"fields"`
	EntityTypes  []string          `json:"entity_types"`
	Partitions   []string          `json:"partitions"`
	Sample       int               `json:"sample_count"`
	PIIPreview   map[string]string `json:"pii_preview"`
	Warnings     []string          `json:"warnings"`
	ReadScopes   []string          `json:"read_scopes"`
	// Columns, RowCounts and Privileges profile the source (kept by the service as the
	// source profile on validation).
	Columns    []domain.ColumnInfo `json:"columns,omitempty"`
	RowCounts  map[string]int64    `json:"row_counts,omitempty"`
	Privileges string              `json:"privileges,omitempty"`
}

type Connector interface {
	Discover(ctx context.Context) (Discovery, error)
	ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error)
	Close() error
}

// Committer is implemented by stream connectors that must acknowledge only after the
// ledger append and checkpoint are durable (at-least-once, §8.1).
type Committer interface {
	AfterCommit(ctx context.Context) error
}

type Env struct {
	ImportRoot string
	// Protected lists absolute paths (files or directories) that file sources must never
	// read, even when they lie under ImportRoot: the platform's data directory entries
	// (bootstrap token, signing keys, secrets, CAS, metadata).
	Protected []string
	HTTP      *http.Client
	// AllowHosts restricts every remote connection (HTTP/OData incl. redirects, Kafka
	// brokers incl. advertised ones, SQL, AMQP) to approved hosts (empty = deny all remote).
	AllowHosts []string
	Now        func() time.Time
	Secrets    SecretResolver
}

// importPath resolves a file-source location under the import root and refuses protected
// platform paths.
func (e Env) importPath(rel string) (string, error) {
	p, err := SafeJoin(e.ImportRoot, rel)
	if err != nil {
		return "", err
	}
	// Compare both the lexical and the symlink-resolved forms, so a root reached through a
	// symlinked parent cannot sidestep the check.
	cands := []string{p}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		cands = append(cands, r)
	}
	for _, prot := range e.Protected {
		if prot == "" {
			continue
		}
		ap, err := filepath.Abs(prot)
		if err != nil {
			return "", ErrUnsafePath
		}
		prots := []string{ap}
		if r, err := filepath.EvalSymlinks(ap); err == nil {
			prots = append(prots, r)
		}
		for _, c := range cands {
			for _, pp := range prots {
				if pathWithin(c, pp) {
					return "", ErrUnsafePath
				}
			}
		}
	}
	return p, nil
}

// pathWithin reports whether p equals dir or lies below it (both absolute, cleaned).
func pathWithin(p, dir string) bool {
	p, dir = filepath.Clean(p), filepath.Clean(dir)
	if samePath(p, dir) {
		return true
	}
	if !strings.HasSuffix(dir, string(os.PathSeparator)) {
		dir += string(os.PathSeparator)
	}
	if runtime.GOOS == "windows" {
		return strings.HasPrefix(strings.ToLower(p), strings.ToLower(dir))
	}
	return strings.HasPrefix(p, dir)
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

type SecretResolver interface {
	Resolve(ref string) (string, error)
}

// SecretEnvPrefix is the only environment-variable prefix an env:// secretRef may name, so a
// source can never borrow platform configuration (SF_DATABASE_URL, SF_S3_*, provider keys).
const SecretEnvPrefix = "SF_SECRET_"

// ValidSecretEnvName reports whether name is an environment variable a source may reference.
func ValidSecretEnvName(name string) bool {
	if !strings.HasPrefix(name, SecretEnvPrefix) || len(name) == len(SecretEnvPrefix) {
		return false
	}
	for _, r := range name {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// ProjectSecretEnvPrefix is the env-variable prefix a project's env:// secrets must carry:
// SF_SECRET_<PROJECT>__ with the project id upper-cased and every other character mapped to
// '_'. The platform operator sets these variables per project, so one project can never
// name another project's (or a shared) secret.
func ProjectSecretEnvPrefix(project string) string {
	var b strings.Builder
	b.WriteString(SecretEnvPrefix)
	for _, r := range strings.ToUpper(project) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	b.WriteString("__")
	return b.String()
}

// ValidProjectSecretEnvName reports whether name is an env secret project may reference.
func ValidProjectSecretEnvName(project, name string) bool {
	pre := ProjectSecretEnvPrefix(project)
	return project != "" && ValidSecretEnvName(name) && strings.HasPrefix(name, pre) && len(name) > len(pre)
}

// SecretFileDirHint names where file:// secrets live, for messages shown to operators.
const SecretFileDirHint = "$SF_DATA_DIR/secrets/<project-id>/"

// GenericProjectSecretEnvPrefix stands for ProjectSecretEnvPrefix in messages that have no
// project to name.
const GenericProjectSecretEnvPrefix = SecretEnvPrefix + "<PROJECT>__"

// SecretRefProblem is SecretRefProblemFor without a project: the advice names the generic
// SF_SECRET_<PROJECT>__<NAME> form, and SF_SECRET_* names are not checked against a scope.
func SecretRefProblem(ref string) string { return SecretRefProblemFor("", ref) }

// SecretRefProblemFor returns why ref is not a usable secretRef in project, naming the form
// that works now, or "" when its form is valid. It covers env:// names outside SF_SECRET_*,
// env:// names outside the project's own SF_SECRET_<PROJECT>__ prefix (an unscoped
// SF_SECRET_* name, or another project's variable), and file:// paths outside the project's
// secrets directory (absolute paths, drive or backslash paths, or paths containing ..). With
// project "" the scope is not checked and the advice uses the generic SF_SECRET_<PROJECT>__
// placeholder. It never reads a secret value.
func SecretRefProblemFor(project, ref string) string {
	pre := GenericProjectSecretEnvPrefix
	if project != "" {
		pre = ProjectSecretEnvPrefix(project)
	}
	switch {
	case ref == "":
		return ""
	case strings.HasPrefix(ref, "vault://"):
		_, _, problem := ParseVaultRef(ref)
		return problem
	case strings.HasPrefix(ref, "env://"):
		name := strings.TrimPrefix(ref, "env://")
		if ValidSecretEnvName(name) {
			if project == "" || ValidProjectSecretEnvName(project, name) {
				return ""
			}
			suggested := pre + suggestSecretEnvSuffix(name)
			return fmt.Sprintf("%s is not scoped to this project: env:// secretRefs must name this project's %s* variable (a shared or another project's secret is never usable); set %s=<value> in the server environment (api, worker and connector; restart them) and use secretRef env://%s", ref, pre, suggested, suggested)
		}
		if strings.HasPrefix(name, "SF_") && !strings.HasPrefix(name, SecretEnvPrefix) {
			return fmt.Sprintf("%s is platform configuration and never a source secret: put the source credential in its own %s<NAME> variable and use secretRef env://%s<NAME>", ref, pre, pre)
		}
		suggested := pre + suggestSecretEnvSuffix(name)
		return fmt.Sprintf("%s is no longer accepted: env:// secretRefs must name the project's %s* variable (A-Z, 0-9, _); set %s=<value> in the server environment (api, worker and connector; restart them) and use secretRef env://%s", ref, pre, suggested, suggested)
	case strings.HasPrefix(ref, "file://"):
		rel := strings.TrimPrefix(ref, "file://")
		if rel != "" && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, "/") && !strings.Contains(rel, "..") && !strings.ContainsAny(rel, ":\\") {
			return ""
		}
		base := filepath.Base(filepath.FromSlash(strings.ReplaceAll(rel, "\\", "/")))
		if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
			base = "<name>"
		}
		return fmt.Sprintf("%s is no longer accepted: file:// secretRefs are relative to the project's secrets directory %s (not the import root); copy the file there and use secretRef file://%s", ref, SecretFileDirHint, base)
	default:
		return fmt.Sprintf("unsupported secret reference scheme in %q (use env://%s<NAME>, file://<name> in %s, or vault://)", ref, pre, SecretFileDirHint)
	}
}

// suggestSecretEnvSuffix maps an unsupported env name to the <NAME> part of SF_SECRET_<PROJECT>__<NAME>:
// it drops SF_SECRET_ and any project prefix (everything up to the first "__"), upper-cases it
// and maps other characters to '_'.
func suggestSecretEnvSuffix(name string) string {
	name = strings.TrimPrefix(name, SecretEnvPrefix)
	if i := strings.Index(name, "__"); i >= 0 && i+2 < len(name) {
		name = name[i+2:]
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(name) {
		if r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if strings.Trim(b.String(), "_") == "" {
		return "<NAME>"
	}
	return b.String()
}

// EnvSecrets resolves env:// (SF_SECRET_* only) and file:// references (inside FileRoot,
// which the service scopes to the project's own secrets directory). With Scoped set (the
// service always sets it) env:// names must also carry ProjectSecretEnvPrefix(Project).
// vault:// references are read from HashiCorp Vault (KV v2) under the project's own
// prefix when Vault is configured.
type EnvSecrets struct {
	FileRoot string
	Project  string
	Scoped   bool
	Vault    *VaultKV
}

func (e EnvSecrets) Resolve(ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	scope := ""
	if e.Scoped {
		scope = e.Project
	}
	if p := SecretRefProblemFor(scope, ref); p != "" {
		return "", errors.New("secret " + p)
	}
	switch {
	case strings.HasPrefix(ref, "env://"):
		name := strings.TrimPrefix(ref, "env://")
		if e.Scoped && !ValidProjectSecretEnvName(e.Project, name) {
			return "", fmt.Errorf("secret %s: env:// references in this project must name a %s* variable", ref, ProjectSecretEnvPrefix(e.Project))
		}
		v := os.Getenv(name)
		if v == "" {
			return "", fmt.Errorf("secret %s is not set in the server environment", ref)
		}
		return v, nil
	case strings.HasPrefix(ref, "file://"):
		p, err := SafeJoin(e.FileRoot, strings.TrimPrefix(ref, "file://"))
		if err != nil {
			return "", fmt.Errorf("secret %s: %w (file:// secrets are read only from %s)", ref, err, SecretFileDirHint)
		}
		b, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("secret %s not found: file:// secrets are read from %s, no longer from the import root; copy the file there", ref, SecretFileDirHint)
		}
		if err != nil {
			return "", fmt.Errorf("secret %s cannot be read: %w", ref, errors.Unwrap(err))
		}
		return strings.TrimSpace(string(b)), nil
	case strings.HasPrefix(ref, "vault://"):
		if e.Vault == nil {
			return "", fmt.Errorf("secret %s: vault:// references need Vault configured on the server (SF_VAULT_ADDR and SF_VAULT_TOKEN_FILE)", ref)
		}
		if e.Project == "" {
			return "", fmt.Errorf("secret %s: vault:// references are resolved only for a project", ref)
		}
		path, field, _ := ParseVaultRef(ref)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		v, err := e.Vault.Read(ctx, e.Project, path, field)
		if err != nil {
			return "", fmt.Errorf("secret %s: %w", ref, err)
		}
		return v, nil
	default:
		return "", fmt.Errorf("unsupported secret reference scheme in %q", ref)
	}
}

var ErrUnsafePath = errors.New("unsafe path")

// SafeJoin resolves rel under root, rejecting absolute paths, traversal and a symlink in
// any path component below root (a symlinked directory would otherwise lead outside it).
func SafeJoin(root, rel string) (string, error) {
	// A leading slash is rejected on every OS: on Windows "/etc/passwd" is not IsAbs but
	// means the root of the current drive, never a file under the import root.
	if root == "" || rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.Contains(rel, "..") || strings.ContainsAny(rel, ":\\") && !strings.HasPrefix(rel, "./") {
		return "", ErrUnsafePath
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", ErrUnsafePath
	}
	absP, err := filepath.Abs(filepath.Join(absRoot, filepath.FromSlash(rel)))
	if err != nil || !strings.HasPrefix(absP, absRoot+string(os.PathSeparator)) {
		return "", ErrUnsafePath
	}
	cur := absRoot
	for _, part := range strings.Split(strings.TrimPrefix(absP, absRoot+string(os.PathSeparator)), string(os.PathSeparator)) {
		cur = filepath.Join(cur, part)
		fi, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			break // the rest does not exist yet; nothing below can be a symlink
		}
		if err != nil {
			return "", ErrUnsafePath // a component that cannot be inspected is not trusted
		}
		// ModeIrregular: Windows directory junctions and other reparse points, which need no
		// privilege to create and redirect like a symlink.
		if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return "", ErrUnsafePath
		}
	}
	return absP, nil //nolint:nilerr // a missing tail cannot contain a symlink
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func sp(s string) *string { return &s }

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}(\.[A-Za-z_][A-Za-z0-9_]{0,62})?$`)

// SupportedAdapters lists the certified adapter ids and their capabilities.
var SupportedAdapters = map[string][]string{
	"csv-v1":               {"batch", "snapshot", "declared-complete"},
	"json-v1":              {"batch", "snapshot", "declared-complete"},
	"jsonl-v1":             {"batch", "snapshot", "declared-complete"},
	"xlsx-v1":              {"batch", "snapshot", "declared-complete", "no-macro", "no-formula"},
	"postgres-snapshot-v1": {"snapshot", "read-only-transaction", "snapshot-boundary"},
	"mysql-snapshot-v1":    {"snapshot", "read-only-transaction", "snapshot-boundary"},
	"rest-v1":              {"pagination", "retry", "incremental-token"},
	"odata-v4":             {"pagination", "retry", "delta-token"},
	"odata-v3":             {"pagination", "retry"},
	"debezium-postgres-v1": {"cdc", "offsets", "transaction-metadata", "snapshot-boundary"},
	"debezium-mysql-v1":    {"cdc", "offsets", "transaction-metadata", "snapshot-boundary"},
	"kafka-v1":             {"stream", "offsets", "no-group-commit"},
	"rabbitmq-mirror-v1":   {"stream", "mirror-queue-only"},
	"webhook-v1":           {"push", "hmac-signature", "replay-protection"},
	"otlp-json-v1":         {"batch", "trace-links"},
}

// Open validates the spec and returns a connector. Credentials are resolved here, inside the
// trusted connector boundary, and never returned or logged.
func Open(spec domain.SourceSpec, env Env) (Connector, error) {
	if _, ok := SupportedAdapters[spec.Adapter]; !ok {
		return nil, fmt.Errorf("unsupported adapter %q", spec.Adapter)
	}
	if env.Now == nil {
		env.Now = time.Now
	}
	env.HTTP = egressClient(env.HTTP, env.AllowHosts)
	if env.Secrets == nil {
		env.Secrets = EnvSecrets{}
	}
	switch spec.Adapter {
	case "csv-v1":
		return newFileConnector(spec, env, "csv")
	case "json-v1", "jsonl-v1":
		return newFileConnector(spec, env, "json")
	case "xlsx-v1":
		return newFileConnector(spec, env, "xlsx")
	case "otlp-json-v1":
		return newFileConnector(spec, env, "otlp")
	case "postgres-snapshot-v1", "mysql-snapshot-v1":
		return newSQLConnector(spec, env)
	case "rest-v1", "odata-v4", "odata-v3":
		return newHTTPConnector(spec, env)
	case "debezium-postgres-v1", "debezium-mysql-v1", "kafka-v1":
		return newStreamConnector(spec, env)
	case "rabbitmq-mirror-v1":
		return newRabbitConnector(spec, env)
	case "webhook-v1":
		return webhookConnector{spec: spec}, nil
	}
	return nil, fmt.Errorf("adapter %q not wired", spec.Adapter)
}

// entityTypeOf is the entity type of records that no table, topic or entity set routes:
// scope.entityType, else the only key type. With several key types and no declaration it is
// "" (undetermined): the service quarantines such records as unknown_entity_type, the same way
// on every read, instead of picking a type by map iteration order (SF-NFR-05).
func entityTypeOf(spec domain.SourceSpec) string {
	if spec.Scope.EntityType != "" {
		return spec.Scope.EntityType
	}
	switch len(spec.Keys) {
	case 0:
		return "record"
	case 1:
		for k := range spec.Keys {
			return k
		}
	}
	return ""
}

// DefaultEntityType is the entity type of a record no table, topic or entity set routes
// ("" when keys declare several types and scope.entityType is not set).
func DefaultEntityType(spec domain.SourceSpec) string { return entityTypeOf(spec) }

// entityTypeFor is the entity type of a record read from one scope item (a table, sheet,
// topic or entity set): its scope.entityTypeMap entry, else entityTypeOf.
func entityTypeFor(spec domain.SourceSpec, item string) string {
	if et, ok := spec.Scope.EntityTypeMap[item]; ok && item != "" {
		return et
	}
	return entityTypeOf(spec)
}

// EntityTypes lists the entity types a spec's records can have (sorted, without "").
func EntityTypes(spec domain.SourceSpec) []string {
	set := map[string]bool{}
	if et := entityTypeOf(spec); et != "" {
		set[et] = true
	}
	for _, et := range spec.Scope.EntityTypeMap {
		set[et] = true
	}
	out := make([]string, 0, len(set))
	for et := range set {
		out = append(out, et)
	}
	sort.Strings(out)
	return out
}

// RoutingScope returns the scope items an adapter routes entity types by ("tables",
// "topics" or "entitySets") and the declared items; "" when the adapter has none.
func RoutingScope(spec domain.SourceSpec) (string, []string) {
	switch spec.Adapter {
	case "postgres-snapshot-v1", "mysql-snapshot-v1", "xlsx-v1":
		return "tables", spec.Scope.Tables
	case "debezium-postgres-v1", "debezium-mysql-v1", "kafka-v1":
		return "topics", spec.Scope.Topics
	case "rest-v1", "odata-v4", "odata-v3":
		return "entitySets", spec.Scope.EntitySets
	}
	return "", nil
}

// piiPreview reports classified fields so onboarding shows what will be tokenized/redacted.
func piiPreview(spec domain.SourceSpec, fields []string) map[string]string {
	out := map[string]string{}
	for _, f := range fields {
		if c, ok := spec.FieldClassifications[f]; ok {
			out[f] = c
			continue
		}
		lf := strings.ToLower(f)
		for _, hint := range []string{"email", "phone", "name", "address", "iban", "passport", "birth"} {
			if strings.Contains(lf, hint) {
				out[f] = "pii?"
			}
		}
	}
	return out
}

// RestrictedClasses are field classifications whose values never leave the trusted boundary
// in clear text (exports tokenize them).
var RestrictedClasses = map[string]bool{"pii": true, "secret": true}

// RecordClassification derives a record's classification from the source spec: a source
// that declares any pii/secret field yields "restricted" records; otherwise "sanitized".
// Records are never labelled "synthetic" on the connector's say-so: real sources use the
// same adapters as fixtures.
func RecordClassification(spec domain.SourceSpec) string {
	for _, c := range spec.FieldClassifications {
		if RestrictedClasses[c] {
			return "restricted"
		}
	}
	return "sanitized"
}

// buildRecord maps a flat field map to a RawRecord according to the spec's event id fields.
func buildRecord(spec domain.SourceSpec, partition, offset string, fields map[string]*string, now time.Time) RawRecord {
	return buildRecordFor(spec, "", partition, offset, fields, now)
}

// buildRecordFor is buildRecord for a record read from one scope item (table, sheet, topic
// or entity set), whose entity type scope.entityTypeMap may declare. With
// schemaVersionField set, the record carries the version named by that field ("" when the
// field is missing, which the engine quarantines as an unknown schema version).
func buildRecordFor(spec domain.SourceSpec, item, partition, offset string, fields map[string]*string, now time.Time) RawRecord {
	get := func(name string) *string {
		if name == "" {
			return nil
		}
		if v, ok := fields[name]; ok && v != nil {
			s := *v
			return &s
		}
		return nil
	}
	r := RawRecord{
		Source: spec.SourceID, Partition: partition, EntityType: entityTypeFor(spec, item), SchemaVersion: spec.SchemaVersion,
		Fields: map[string]*string{}, ObservedTime: now.UTC().Format(time.RFC3339Nano), Classification: RecordClassification(spec),
	}
	if offset != "" {
		r.Offset = sp(offset)
	}
	r.EventID = get(spec.EventID.Field)
	if o := get(spec.EventID.OffsetField); o != nil {
		r.Offset = o
	}
	if p := get(spec.EventID.PartitionField); p != nil {
		r.Partition = *p
	}
	r.Op = get(spec.EventID.OpField)
	if r.Op == nil {
		r.Op = sp("SNAPSHOT")
	}
	r.CausationRef = get(spec.EventID.CausationField)
	r.CorrelationRef = get(spec.EventID.CorrelationField)
	r.TraceRef = get(spec.EventID.TraceField)
	r.SpanRef = get(spec.EventID.SpanField)
	r.ParentSpanRef = get(spec.EventID.ParentSpanField)
	r.TransactionRef = get(spec.EventID.TransactionField)
	r.EventTime = get(spec.Time.EventTimeField)
	if spec.SchemaVersionField != "" {
		r.SchemaVersion = ""
		if v := get(spec.SchemaVersionField); v != nil {
			r.SchemaVersion = *v
		}
	}
	meta := map[string]bool{}
	for _, m := range []string{spec.EventID.Field, spec.EventID.OffsetField, spec.EventID.PartitionField, spec.EventID.OpField, spec.EventID.CausationField, spec.EventID.CorrelationField, spec.EventID.TraceField, spec.EventID.SpanField, spec.EventID.ParentSpanField, spec.EventID.TransactionField, spec.Time.EventTimeField, spec.SchemaVersionField} {
		if m != "" {
			meta[m] = true
		}
	}
	for k, v := range fields {
		if !meta[k] {
			r.Fields[k] = v
		}
	}
	return r
}

func maxBytes(spec domain.SourceSpec) int64 {
	if spec.Limits.MaxBytes > 0 {
		return spec.Limits.MaxBytes
	}
	return 256 << 20
}

func maxColumns(spec domain.SourceSpec) int {
	if spec.Limits.MaxColumns > 0 {
		return spec.Limits.MaxColumns
	}
	return 512
}
