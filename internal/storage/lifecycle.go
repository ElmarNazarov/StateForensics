package storage

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// AuditCheckpoint marks the head of the audit chain pruned by audit retention: the events up
// to Seq are gone, Hash is the hash of event Seq (the prev_hash of the first kept event) and
// Pruned counts every event pruned so far. The service signs the checkpoint with the
// deployment's Ed25519 key, so whoever can write a backup or the database cannot forge a
// checkpoint that hides removed events (§17.3).
type AuditCheckpoint struct {
	Seq       int64     `json:"seq"`
	Hash      string    `json:"hash"`
	Pruned    int64     `json:"pruned"`
	Time      time.Time `json:"time"`
	KeyID     string    `json:"key_id,omitempty"`
	Signature string    `json:"signature,omitempty"`
}

// SigningPayload is the canonical byte string the checkpoint signature covers.
func (c AuditCheckpoint) SigningPayload() []byte {
	b, _ := json.Marshal(map[string]any{"v": "sf-audit-checkpoint-1", "seq": c.Seq, "hash": c.Hash, "pruned": c.Pruned,
		"time": c.Time.UTC().Format(time.RFC3339Nano), "key_id": c.KeyID})
	return b
}

// OutboxEvent is one state-change event of the transactional outbox. ID increases
// monotonically; consumers deduplicate redeliveries by it.
type OutboxEvent struct {
	ID        int64           `json:"id"`
	ProjectID string          `json:"project_id"`
	Topic     string          `json:"topic"`
	Key       string          `json:"key"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// Outbox topics.
const TopicJobState = "job.state"

// outboxFor returns the outbox event a write of kind from old to new produces (nil when the
// write changes no published state). Job documents publish every state transition; the
// event is written in the same transaction as the job document.
func outboxFor(kind string, oldDoc, newDoc []byte) *OutboxEvent {
	if kind != KJob || len(newDoc) == 0 {
		return nil
	}
	type jobHead struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
		Kind      string `json:"kind"`
		State     string `json:"state"`
		Attempts  int    `json:"attempts"`
	}
	var n, o jobHead
	if json.Unmarshal(newDoc, &n) != nil || n.State == "" {
		return nil
	}
	if len(oldDoc) > 0 {
		_ = json.Unmarshal(oldDoc, &o)
		if o.State == n.State {
			return nil
		}
	}
	p, _ := json.Marshal(map[string]any{"job_id": n.ID, "project_id": n.ProjectID, "kind": n.Kind, "state": n.State, "previous_state": o.State, "attempts": n.Attempts})
	return &OutboxEvent{ProjectID: n.ProjectID, Topic: TopicJobState, Key: n.ID, Payload: p}
}

// ---------------------------------------------------------------- crosswalk integrity

var (
	rfc3339Re  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}(\.\d+)?([Zz]|[+-]\d{2}:\d{2})$`)
	dateOnlyRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// crosswalkInstant parses a validity bound the way the engine does (RFC 3339 with offset, or
// a date at UTC midnight). ok is false for a bound the engine never applies.
func crosswalkInstant(s string) (t time.Time, set, ok bool) {
	if s == "" {
		return time.Time{}, false, true
	}
	switch {
	case dateOnlyRe.MatchString(s):
		t, err := time.Parse("2006-01-02", s)
		return t, true, err == nil
	case rfc3339Re.MatchString(s):
		n := strings.ToUpper(strings.Replace(s, " ", "T", 1))
		t, err := time.Parse(time.RFC3339Nano, n)
		return t, true, err == nil
	}
	return time.Time{}, true, false
}

// CheckCrosswalkRevision enforces the identity constraint of a crosswalk revision (§7): an
// external key (source, namespace, external id) maps to at most one approved logical id of
// one entity type at any instant. Entries the engine never applies (not approved, a logical
// id without an entity type, an unparseable validity bound) are not constrained. PostgreSQL
// enforces the same rule with an exclusion constraint on crosswalk_entries.
func CheckCrosswalkRevision(doc []byte) error {
	var rev struct {
		Entries []struct {
			Source     string `json:"source"`
			Namespace  string `json:"namespace"`
			ExternalID string `json:"externalId"`
			LogicalID  string `json:"logicalId"`
			Status     string `json:"status"`
			ValidFrom  string `json:"validFrom"`
			ValidTo    string `json:"validTo"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(doc, &rev); err != nil {
		return nil //nolint:nilerr // not a crosswalk revision document; nothing to constrain
	}
	type span struct {
		from, to       time.Time
		hasFrom, hasTo bool
		logical        string
	}
	seen := map[string][]span{}
	for _, e := range rev.Entries {
		et, _, found := strings.Cut(e.LogicalID, ":")
		if e.Status != "approved" || !found || et == "" {
			continue
		}
		f, hf, okf := crosswalkInstant(e.ValidFrom)
		t, ht, okt := crosswalkInstant(e.ValidTo)
		if !okf || !okt {
			continue
		}
		k := e.Source + "\x1f" + e.Namespace + "\x1f" + e.ExternalID + "\x1f" + et
		cur := span{f, t, hf, ht, e.LogicalID}
		for _, o := range seen[k] {
			// [from, to) intervals overlap unless one ends at or before the other starts.
			if (cur.hasTo && o.hasFrom && !cur.to.After(o.from)) || (o.hasTo && cur.hasFrom && !o.to.After(cur.from)) {
				continue
			}
			return fmt.Errorf("%w: crosswalk key %s/%s/%s maps to %s and %s over an overlapping validity", ErrConflict, e.Source, e.Namespace, e.ExternalID, o.logical, e.LogicalID)
		}
		seen[k] = append(seen[k], cur)
	}
	return nil
}

// ---------------------------------------------------------------- streamed backup

// backupStream writes a version-1 backup document incrementally (same JSON shape as
// backupDoc), so a large store is never materialised in memory.
type backupStream struct {
	w     *bufio.Writer
	err   error
	first bool
}

func newBackupStream(w io.Writer, taken time.Time, cp *AuditCheckpoint) *backupStream {
	b := &backupStream{w: bufio.NewWriterSize(w, 1<<20)}
	t, _ := json.Marshal(taken)
	b.raw(`{"version":1,"taken":` + string(t))
	if cp != nil && cp.Seq > 0 {
		c, _ := json.Marshal(cp)
		b.raw(`,"audit_checkpoint":` + string(c))
	}
	return b
}

func (b *backupStream) raw(s string) {
	if b.err == nil {
		_, b.err = b.w.WriteString(s)
	}
}

func (b *backupStream) open(field string) {
	b.raw(`,"` + field + `":[`)
	b.first = true
}

func (b *backupStream) item(v any) {
	if b.err != nil {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		b.err = err
		return
	}
	if !b.first {
		b.raw(",")
	}
	b.first = false
	if b.err == nil {
		_, b.err = b.w.Write(raw)
	}
}

func (b *backupStream) close() { b.raw("]") }

func (b *backupStream) finish() error {
	b.raw(`,"idempotency":{}}` + "\n")
	if b.err != nil {
		return b.err
	}
	return b.w.Flush()
}
