package storage

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

type objKey struct{ kind, project, id string }

// FileStore is an embedded store: in-memory indexes with write-through persistence to a
// directory. Object, lease and idempotency writes are appended to a journal (objects.log,
// fsynced per write) that is compacted into objects.json (rewritten atomically) once it
// outgrows the snapshot, so a write costs O(record), not O(all objects). Events and audit
// are append-only JSONL. Dir == "" keeps everything in memory (tests).
type FileStore struct {
	mu       sync.RWMutex
	dir      string
	objects  map[objKey]json.RawMessage
	events   map[string][]storedEvent // project → ordered
	byOffset map[string]string        // project|source|partition|offset → content digest
	byID     map[string]string        // project|source|event_id → content digest
	seq      int64
	audit    []domain.AuditEvent
	leases   map[string]lease
	idem     map[string][2]string
	lock     *os.File // exclusive inter-process lock on dir (nil in memory mode)
	auditCP  AuditCheckpoint
	anchors  []AuditAnchor // signed audit head anchors, persisted in the snapshot
	// Transactional outbox: persisted with the objects snapshot, so a job write and its
	// outbox event land in the same atomic file replacement.
	outbox    []OutboxEvent
	outboxSeq int64
	outboxPos map[string]int64
	// epoch is the generation of objects.json; journal records of another generation are
	// leftovers of a compaction interrupted after the snapshot was replaced and are ignored.
	epoch     int64
	snapBytes int64 // size of the last objects.json
	logBytes  int64 // size of objects.log
	evBytes   int64 // size of events.jsonl
	// intern shares the strings repeated by many events (project, source, partition, entity
	// type, batch): one copy each instead of one per event.
	intern map[string]string
}

// storedEvent is a ledger event in the store's index. With a directory, its body (Event,
// most of its size) is not kept in memory but read back from line [pos, pos+n) of
// events.jsonl, so a ledger of millions of events fits in memory (SF-NFR-01).
type storedEvent struct {
	domain.LedgerEvent
	pos int64
	n   int
}

// journalCompactFloor: the journal is compacted once it is larger than both this and the
// last snapshot (amortised O(1) per write).
const journalCompactFloor = 16 << 20

// journalRec is one object, lease or idempotency write.
type journalRec struct {
	Epoch   int64           `json:"epoch"`
	Op      string          `json:"op"` // put | del | lease | unlease | idem
	Kind    string          `json:"kind,omitempty"`
	Project string          `json:"project,omitempty"`
	ID      string          `json:"id,omitempty"`
	Doc     json.RawMessage `json:"doc,omitempty"`
	Lease   *lease          `json:"lease,omitempty"`
	Idem    *[2]string      `json:"idem,omitempty"`
	// Outbox is the outbox event of a put, journaled in the same record as the write.
	Outbox *OutboxEvent `json:"outbox,omitempty"`
}

type lease struct {
	Owner   string    `json:"owner"`
	Expires time.Time `json:"expires"`
}

func NewFileStore(dir string) (*FileStore, error) {
	s := &FileStore{dir: dir, objects: map[objKey]json.RawMessage{}, events: map[string][]storedEvent{}, intern: map[string]string{}, byOffset: map[string]string{}, byID: map[string]string{}, leases: map[string]lease{}, idem: map[string][2]string{},
		outboxPos: map[string]int64{}}
	if dir == "" {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	// The store keeps its state in memory and rewrites objects.json from that snapshot, so
	// a second process on the same directory would silently overwrite this one's writes and
	// reuse ledger/audit sequence numbers. Hold an exclusive OS lock for the store's life.
	l, err := lockDir(dir)
	if err != nil {
		return nil, err
	}
	s.lock = l
	if err := s.load(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

type snapshot struct {
	Epoch     int64                `json:"epoch,omitempty"`
	Objects   []snapObj            `json:"objects"`
	Leases    map[string]lease     `json:"leases"`
	Idem      map[string][2]string `json:"idempotency"`
	AuditCP   *AuditCheckpoint     `json:"audit_checkpoint,omitempty"`
	Anchors   []AuditAnchor        `json:"audit_anchors,omitempty"`
	Outbox    []OutboxEvent        `json:"outbox,omitempty"`
	OutboxSeq int64                `json:"outbox_seq,omitempty"`
	OutboxPos map[string]int64     `json:"outbox_positions,omitempty"`
}

type snapObj struct {
	Kind    string          `json:"kind"`
	Project string          `json:"project"`
	ID      string          `json:"id"`
	Doc     json.RawMessage `json:"doc"`
}

func (s *FileStore) load() error {
	b, err := os.ReadFile(filepath.Join(s.dir, "objects.json"))
	if err == nil {
		var sn snapshot
		if err := json.Unmarshal(b, &sn); err != nil {
			return fmt.Errorf("objects.json: %w", err)
		}
		for _, o := range sn.Objects {
			s.objects[objKey{o.Kind, o.Project, o.ID}] = o.Doc
		}
		if sn.Leases != nil {
			s.leases = sn.Leases
		}
		if sn.Idem != nil {
			s.idem = sn.Idem
		}
		if sn.AuditCP != nil {
			s.auditCP = *sn.AuditCP
		}
		s.anchors = sn.Anchors
		s.outbox, s.outboxSeq = sn.Outbox, sn.OutboxSeq
		if sn.OutboxPos != nil {
			s.outboxPos = sn.OutboxPos
		}
		s.epoch, s.snapBytes = sn.Epoch, int64(len(b))
	} else if !os.IsNotExist(err) {
		return err
	}
	logPath := filepath.Join(s.dir, "objects.log")
	if err := readJSONL(logPath, func(raw []byte) error {
		var r journalRec
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		if r.Epoch == s.epoch {
			s.apply(r)
		}
		return nil
	}); err != nil {
		return err
	}
	if fi, err := os.Stat(logPath); err == nil {
		s.logBytes = fi.Size()
	}
	if err := readJSONLAt(filepath.Join(s.dir, "events.jsonl"), func(raw []byte, off int64) error {
		var e domain.LedgerEvent
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		s.indexEvent(e, off, len(raw))
		return nil
	}); err != nil {
		return err
	}
	if fi, err := os.Stat(filepath.Join(s.dir, "events.jsonl")); err == nil {
		s.evBytes = fi.Size()
	}
	return readJSONL(filepath.Join(s.dir, "audit.jsonl"), func(raw []byte) error {
		var a domain.AuditEvent
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		// The checkpoint is persisted before audit.jsonl is rewritten by a prune: events it
		// already covers are dropped if a crash came in between.
		if a.Seq > s.auditCP.Seq {
			s.audit = append(s.audit, a)
		}
		return nil
	})
}

// readJSONL calls fn for every record. A final line without a terminating newline is a write
// torn by a crash: if it does not parse it is dropped and the file is truncated to the last
// complete record; if it parses, only the newline was lost and it is restored. Any other
// unparsable line is corruption and is reported.
func readJSONL(path string, fn func([]byte) error) error {
	return readJSONLAt(path, func(raw []byte, _ int64) error { return fn(raw) })
}

// readJSONLAt is readJSONL with each record's byte offset in the file.
func readJSONLAt(path string, fn func(raw []byte, off int64) error) error {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, 1<<20)
	var off int64
	for {
		line, rerr := r.ReadBytes('\n')
		if rerr != nil && rerr != io.EOF {
			f.Close()
			return rerr
		}
		torn := rerr == io.EOF
		if len(strings.TrimSpace(string(line))) > 0 {
			if err := fn(line, off); err != nil {
				if !torn {
					f.Close()
					return fmt.Errorf("%s: record at byte %d: %w", filepath.Base(path), off, err)
				}
				f.Close()
				return os.Truncate(path, off)
			}
		}
		off += int64(len(line))
		if torn {
			if err := f.Close(); err != nil {
				return err
			}
			if len(strings.TrimSpace(string(line))) > 0 {
				// The record is complete but its newline was torn off: restore it, or the
				// next append would glue a record onto this one.
				return appendNewline(path)
			}
			return nil
		}
	}
}

func appendNewline(path string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write([]byte{'\n'}); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (s *FileStore) share(v string) string {
	if c, ok := s.intern[v]; ok {
		return c
	}
	s.intern[v] = v
	return v
}

// indexEvent adds an event to the index; with a directory, its body stays in events.jsonl at
// [pos, pos+n) (pos < 0: the body is not on disk yet and is kept).
func (s *FileStore) indexEvent(e domain.LedgerEvent, pos int64, n int) {
	if e.Seq > s.seq {
		s.seq = e.Seq
	}
	e.ProjectID, e.Source, e.Partition, e.EntityType, e.BatchID = s.share(e.ProjectID), s.share(e.Source), s.share(e.Partition), s.share(e.EntityType), s.share(e.BatchID)
	if s.dir != "" && pos >= 0 {
		e.Event = nil
	}
	if e.Offset != "" {
		s.byOffset[e.ProjectID+"|"+e.Source+"|"+e.Partition+"|"+e.Offset] = e.ContentDigest
	}
	idk := e.ProjectID + "|" + e.Source + "|" + e.EventID
	if _, ok := s.byID[idk]; !ok {
		s.byID[idk] = e.ContentDigest
		s.events[e.ProjectID] = append(s.events[e.ProjectID], storedEvent{LedgerEvent: e, pos: pos, n: n})
	}
}

// apply replays one journal record onto the in-memory state.
func (s *FileStore) apply(r journalRec) {
	switch r.Op {
	case "put":
		s.objects[objKey{r.Kind, r.Project, r.ID}] = r.Doc
		if r.Outbox != nil {
			s.outbox = append(s.outbox, *r.Outbox)
			s.outboxSeq = max(s.outboxSeq, r.Outbox.ID)
		}
	case "del":
		delete(s.objects, objKey{r.Kind, r.Project, r.ID})
	case "lease":
		if r.Lease != nil {
			s.leases[r.ID] = *r.Lease
		}
	case "unlease":
		delete(s.leases, r.ID)
	case "idem":
		if r.Idem != nil {
			s.idem[r.ID] = *r.Idem
		}
	}
}

// journal appends write records (already applied in memory) durably, and compacts the
// journal into a new snapshot once it outgrows the last one.
func (s *FileStore) journal(recs ...journalRec) error {
	if s.dir == "" {
		return nil
	}
	var buf []byte
	for _, r := range recs {
		r.Epoch = s.epoch
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		buf = append(append(buf, b...), '\n')
	}
	path := filepath.Join(s.dir, "objects.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Truncate(st.Size())
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(st.Size())
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	s.logBytes = st.Size() + int64(len(buf))
	if s.logBytes > max(journalCompactFloor, s.snapBytes) {
		return s.persist()
	}
	return nil
}

func putRec(k objKey, doc json.RawMessage) journalRec {
	return journalRec{Op: "put", Kind: k.kind, Project: k.project, ID: k.id, Doc: doc}
}

// persist compacts: it writes the whole state as a new generation of objects.json and then
// empties the journal. Records left in the journal by a crash in between belong to the
// previous generation and are ignored on load.
func (s *FileStore) persist() error {
	if s.dir == "" {
		return nil
	}
	next := s.epoch + 1
	sn := snapshot{Epoch: next, Leases: s.leases, Idem: s.idem, Anchors: s.anchors, Outbox: s.outbox, OutboxSeq: s.outboxSeq, OutboxPos: s.outboxPos}
	if s.auditCP.Seq > 0 {
		cp := s.auditCP
		sn.AuditCP = &cp
	}
	for k, v := range s.objects {
		sn.Objects = append(sn.Objects, snapObj{k.kind, k.project, k.id, v})
	}
	sort.Slice(sn.Objects, func(i, j int) bool {
		a, b := sn.Objects[i], sn.Objects[j]
		return a.Kind+a.Project+a.ID < b.Kind+b.Project+b.ID
	})
	b, err := json.Marshal(sn)
	if err != nil {
		return err
	}
	if err := replaceFile(filepath.Join(s.dir, "objects.json"), func(f *os.File) error {
		_, err := f.Write(b)
		return err
	}); err != nil {
		return err
	}
	s.epoch, s.snapBytes = next, int64(len(b))
	if err := os.Truncate(filepath.Join(s.dir, "objects.log"), 0); err != nil && !os.IsNotExist(err) {
		return nil // the snapshot is durable; stale records of the old generation are ignored
	}
	s.logBytes = 0
	return nil
}

// replaceFile atomically replaces path: write to a temp file, fsync it, rename it over path
// and fsync the directory, so a crash leaves either the old or the new complete file.
func replaceFile(path string, write func(*os.File) error) error {
	tmp, err := writeTemp(path, write)
	if err != nil {
		return err
	}
	return commitTemp(tmp, path)
}

// writeTemp writes and fsyncs the replacement of path into path+".tmp" and closes it. On
// failure the temp file is removed.
func writeTemp(path string, write func(*os.File) error) (string, error) {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// commitTemp renames a temp file written by writeTemp over path and fsyncs the directory.
// On Windows a file cannot be renamed over while any handle to it is open, so callers close
// their handles on path first.
func commitTemp(tmp, path string) error {
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// syncDir makes a rename durable. Not supported on every platform (Windows), so best effort.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

func writeJSONL(f *os.File, items ...any) error {
	w := bufio.NewWriter(f)
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			return err
		}
		w.Write(b)
		w.WriteByte('\n')
	}
	return w.Flush()
}

// appendJSONL appends records and fsyncs. On failure the file is cut back to its previous
// length so a partial record never sits in front of later appends.
func appendJSONL(path string, items ...any) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := writeJSONL(f, items...); err != nil {
		_ = f.Truncate(st.Size())
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(st.Size())
		return err
	}
	return nil
}

// appendLines appends complete lines and fsyncs, like appendJSONL, and returns the file's new
// size.
func appendLines(path string, lines [][]byte) (int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	w := bufio.NewWriter(f)
	n := st.Size()
	for _, l := range lines {
		w.Write(l)
		n += int64(len(l))
	}
	if err := w.Flush(); err != nil {
		_ = f.Truncate(st.Size())
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(st.Size())
		return 0, err
	}
	return n, nil
}

func (s *FileStore) Create(_ context.Context, kind, project, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if kind == KCrosswalk {
		if err := CheckCrosswalkRevision(b); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := objKey{kind, project, id}
	if _, ok := s.objects[k]; ok {
		return ErrConflict
	}
	s.objects[k] = b
	rec := putRec(k, b)
	rec.Outbox = s.publish(kind, nil, b)
	return s.journal(rec)
}

// publish appends the outbox event of a write (caller holds the lock) and returns it, so
// the caller journals it in the same record as the write.
func (s *FileStore) publish(kind string, oldDoc, newDoc []byte) *OutboxEvent {
	ev := outboxFor(kind, oldDoc, newDoc)
	if ev == nil {
		return nil
	}
	s.outboxSeq++
	ev.ID, ev.CreatedAt = s.outboxSeq, time.Now().UTC()
	s.outbox = append(s.outbox, *ev)
	return ev
}

func (s *FileStore) Put(_ context.Context, kind, project, id string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if kind == KCrosswalk {
		if err := CheckCrosswalkRevision(b); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	k := objKey{kind, project, id}
	rec := putRec(k, b)
	rec.Outbox = s.publish(kind, s.objects[k], b)
	s.objects[k] = b
	return s.journal(rec)
}

func (s *FileStore) Update(_ context.Context, kind, project, id string, out any, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := objKey{kind, project, id}
	raw, ok := s.objects[k]
	if !ok {
		return ErrNotFound
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	if kind == KCrosswalk {
		if err := CheckCrosswalkRevision(b); err != nil {
			return err
		}
	}
	rec := putRec(k, b)
	rec.Outbox = s.publish(kind, raw, b)
	s.objects[k] = b
	return s.journal(rec)
}

func (s *FileStore) Get(_ context.Context, kind, project, id string, out any) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	raw, ok := s.objects[objKey{kind, project, id}]
	if !ok {
		return ErrNotFound
	}
	return json.Unmarshal(raw, out)
}

func matchWhere(raw json.RawMessage, where map[string]any) bool {
	if len(where) == 0 {
		return true
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for k, want := range where {
		got, ok := m[k]
		if !ok {
			return false
		}
		wb, _ := json.Marshal(want)
		gb, _ := json.Marshal(got)
		if string(wb) != string(gb) {
			return false
		}
	}
	return true
}

func (s *FileStore) List(_ context.Context, kind, project string, q ListQuery, out any) (string, error) {
	s.mu.RLock()
	var ids []string
	for k, v := range s.objects {
		if k.kind == kind && (project == "*" || k.project == project) && matchWhere(v, q.Where) {
			ids = append(ids, k.project+"\x00"+k.id)
		}
	}
	sort.Strings(ids)
	if q.Desc {
		sort.Sort(sort.Reverse(sort.StringSlice(ids)))
	}
	limit := q.Limit
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	var raws []json.RawMessage
	next, last := "", ""
	for _, pid := range ids {
		parts := strings.SplitN(pid, "\x00", 2)
		id := parts[1]
		// A cross-project listing is ordered by project then id, so its cursor is the
		// composite key; comparing the bare id would skip later projects' smaller ids.
		cur := id
		if project == "*" {
			cur = pid
		}
		if q.After != "" && ((!q.Desc && cur <= q.After) || (q.Desc && cur >= q.After)) {
			continue
		}
		if len(raws) == limit {
			next = last
			break
		}
		raws = append(raws, s.objects[objKey{kind, parts[0], id}])
		last = cur
	}
	s.mu.RUnlock()
	arr := "[" + joinRaw(raws) + "]"
	if err := json.Unmarshal([]byte(arr), out); err != nil {
		return "", err
	}
	return next, nil
}

func joinRaw(r []json.RawMessage) string {
	parts := make([]string, len(r))
	for i, x := range r {
		parts[i] = string(x)
	}
	return strings.Join(parts, ",")
}

func (s *FileStore) Delete(_ context.Context, kind, project, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := objKey{kind, project, id}
	if _, ok := s.objects[k]; !ok {
		return ErrNotFound
	}
	delete(s.objects, k)
	return s.journal(journalRec{Op: "del", Kind: kind, Project: project, ID: id})
}

func (s *FileStore) DeleteProject(_ context.Context, project string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.objects {
		if k.project == project || (k.kind == KJob && k.project == GlobalProject && docProject(v) == project) {
			delete(s.objects, k)
		}
	}
	// Job documents live in the global namespace and idempotency records are keyed by
	// "project|kind|actor|key": both are part of the project and go with it (§17.3).
	for k := range s.idem {
		if strings.HasPrefix(k, project+"|") {
			delete(s.idem, k)
		}
	}
	kept := s.outbox[:0]
	for _, ev := range s.outbox {
		if ev.ProjectID != project {
			kept = append(kept, ev)
		}
	}
	s.outbox = kept
	delete(s.events, project)
	for k := range s.byID {
		if strings.HasPrefix(k, project+"|") {
			delete(s.byID, k)
		}
	}
	for k := range s.byOffset {
		if strings.HasPrefix(k, project+"|") {
			delete(s.byOffset, k)
		}
	}
	if err := s.rewriteEvents(); err != nil {
		return err
	}
	return s.persist()
}

// rewriteEvents rewrites events.jsonl with the indexed events: lines of events read from the
// log are copied, events held in memory (restored from a backup) are written out. The index
// then points at the new file and keeps no bodies.
func (s *FileStore) rewriteEvents() error {
	if s.dir == "" {
		return nil
	}
	path := filepath.Join(s.dir, "events.jsonl")
	old, err := os.Open(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	closeOld := func() {
		if old != nil {
			_ = old.Close()
			old = nil
		}
	}
	defer closeOld()
	type place struct {
		project string
		i       int
		pos     int64
		n       int
	}
	var places []place
	var size int64
	tmp, err := writeTemp(path, func(f *os.File) error {
		w := bufio.NewWriterSize(f, 1<<20)
		for project, evs := range s.events {
			for i, e := range evs {
				var line []byte
				if e.pos >= 0 && old != nil {
					line = make([]byte, e.n)
					if _, err := old.ReadAt(line, e.pos); err != nil {
						return fmt.Errorf("events.jsonl: event %d: %w", e.Seq, err)
					}
				} else {
					b, err := json.Marshal(e.LedgerEvent)
					if err != nil {
						return err
					}
					line = append(b, '\n')
				}
				if _, err := w.Write(line); err != nil {
					return err
				}
				places = append(places, place{project, i, size, len(line)})
				size += int64(len(line))
			}
		}
		return w.Flush()
	})
	// The old log is closed before the new one replaces it: Windows refuses to rename over a
	// file that still has an open handle.
	closeOld()
	if err != nil {
		return err
	}
	if err := commitTemp(tmp, path); err != nil {
		return err
	}
	for _, p := range places {
		e := &s.events[p.project][p.i]
		e.pos, e.n, e.Event = p.pos, p.n, nil
	}
	s.evBytes = size
	return nil
}

// withBodies returns the events with their bodies, read from events.jsonl where needed.
func (s *FileStore) withBodies(evs []storedEvent) ([]domain.LedgerEvent, error) {
	out := make([]domain.LedgerEvent, len(evs))
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	var buf []byte
	for i, e := range evs {
		out[i] = e.LedgerEvent
		if e.Event != nil || s.dir == "" || e.pos < 0 {
			continue
		}
		if f == nil {
			var err error
			if f, err = os.Open(filepath.Join(s.dir, "events.jsonl")); err != nil {
				return nil, err
			}
		}
		if cap(buf) < e.n {
			buf = make([]byte, e.n)
		}
		if _, err := f.ReadAt(buf[:e.n], e.pos); err != nil {
			return nil, fmt.Errorf("events.jsonl: event %d: %w", e.Seq, err)
		}
		var line domain.LedgerEvent
		if err := json.Unmarshal(buf[:e.n], &line); err != nil {
			return nil, fmt.Errorf("events.jsonl: event %d: %w", e.Seq, err)
		}
		if line.Seq != e.Seq || line.EventID != e.EventID {
			return nil, fmt.Errorf("events.jsonl: event %d: the log does not match the index", e.Seq)
		}
		out[i].Event = line.Event
	}
	return out, nil
}

func (s *FileStore) AppendEvents(_ context.Context, project string, evs []domain.LedgerEvent) (LedgerResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var res LedgerResult
	var toWrite []any
	pendingOff := map[string]string{}
	pendingID := map[string]string{}
	for _, e := range evs {
		e.ProjectID = project
		offKey := project + "|" + e.Source + "|" + e.Partition + "|" + e.Offset
		idKey := project + "|" + e.Source + "|" + e.EventID
		if e.Offset != "" {
			prev, ok := s.byOffset[offKey]
			if !ok {
				prev, ok = pendingOff[offKey]
			}
			if ok && prev != e.ContentDigest {
				res.Conflicts = append(res.Conflicts, e)
				continue
			}
			if ok {
				res.Duplicates++
				continue
			}
		}
		prev, ok := s.byID[idKey]
		if !ok {
			prev, ok = pendingID[idKey]
		}
		if ok && prev != e.ContentDigest {
			res.Conflicts = append(res.Conflicts, e)
			continue
		}
		if ok {
			// Same event at a new offset: record delivery, do not create a new logical event.
			res.Redelivered++
			if e.Offset != "" {
				pendingOff[offKey] = e.ContentDigest
				s.seq++
				e.Seq = s.seq
				toWrite = append(toWrite, e)
			}
			continue
		}
		s.seq++
		e.Seq = s.seq
		if e.Offset != "" {
			pendingOff[offKey] = e.ContentDigest
		}
		pendingID[idKey] = e.ContentDigest
		res.Inserted = append(res.Inserted, e)
		toWrite = append(toWrite, e)
	}
	pos := make([]int64, len(toWrite))
	lens := make([]int, len(toWrite))
	if s.dir != "" && len(toWrite) > 0 {
		lines := make([][]byte, len(toWrite))
		off := s.evBytes
		for i, it := range toWrite {
			b, err := json.Marshal(it)
			if err != nil {
				return LedgerResult{}, err
			}
			lines[i] = append(b, '\n')
			pos[i], lens[i] = off, len(lines[i])
			off += int64(len(lines[i]))
		}
		end, err := appendLines(filepath.Join(s.dir, "events.jsonl"), lines)
		if err != nil {
			return LedgerResult{}, err
		}
		if base := end - (off - s.evBytes); base != s.evBytes {
			// The file was not where the index left it: place the lines where they landed.
			for i := range pos {
				pos[i] += base - s.evBytes
			}
		}
		s.evBytes = end
	} else {
		for i := range pos {
			pos[i] = -1
		}
	}
	for i, it := range toWrite {
		s.indexEvent(it.(domain.LedgerEvent), pos[i], lens[i])
	}
	return res, nil
}

func (s *FileStore) ListEvents(_ context.Context, project string, f EventFilter) ([]domain.LedgerEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	want := map[string]bool{}
	for _, x := range f.Sources {
		want[x] = true
	}
	var sel []storedEvent
	for _, e := range s.events[project] {
		if e.Seq <= f.AfterSeq || (len(want) > 0 && !want[e.Source]) {
			continue
		}
		sel = append(sel, e)
		if f.Limit > 0 && len(sel) >= f.Limit {
			break
		}
	}
	if len(sel) == 0 {
		return nil, nil
	}
	return s.withBodies(sel)
}

func (s *FileStore) PurgeEvents(_ context.Context, project, source string, seqs []int64) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	drop := make(map[int64]bool, len(seqs))
	for _, q := range seqs {
		drop[q] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.events[project][:0]
	n := 0
	for _, e := range s.events[project] {
		if e.Source == source && drop[e.Seq] {
			delete(s.byID, project+"|"+e.Source+"|"+e.EventID)
			if e.Offset != "" {
				delete(s.byOffset, project+"|"+e.Source+"|"+e.Partition+"|"+e.Offset)
			}
			n++
			continue
		}
		kept = append(kept, e)
	}
	s.events[project] = kept
	return n, s.rewriteEvents()
}

func (s *FileStore) CommitCheckpoint(_ context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := objKey{KCheckpoint, project, cp.ID}
	if raw, ok := s.objects[k]; ok {
		var cur domain.Checkpoint
		_ = json.Unmarshal(raw, &cur)
		if cur.Seq != expectedSeq {
			return ErrConflict
		}
	} else if expectedSeq != 0 {
		return ErrConflict
	}
	cp.Seq = expectedSeq + 1
	b, _ := json.Marshal(cp)
	s.objects[k] = b
	return s.journal(putRec(k, b))
}

func (s *FileStore) AcquireLease(_ context.Context, name, owner string, ttl time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if l, ok := s.leases[name]; ok && l.Owner != owner && l.Expires.After(now) {
		return false, nil
	}
	l := lease{Owner: owner, Expires: now.Add(ttl)}
	s.leases[name] = l
	return true, s.journal(journalRec{Op: "lease", ID: name, Lease: &l})
}

func (s *FileStore) ReleaseLease(_ context.Context, name, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.leases[name]; ok && l.Owner == owner {
		delete(s.leases, name)
		return s.journal(journalRec{Op: "unlease", ID: name})
	}
	return nil
}

func (s *FileStore) AppendAudit(_ context.Context, e domain.AuditEvent) (domain.AuditEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// After a prune that removed every event the chain continues from the checkpoint.
	prev, last := s.auditCP.Hash, s.auditCP.Seq
	if n := len(s.audit); n > 0 {
		prev, last = s.audit[n-1].Hash, s.audit[n-1].Seq
	}
	e.Seq = last + 1
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	e = sealAudit(prev, e)
	if s.dir != "" {
		if err := appendJSONL(filepath.Join(s.dir, "audit.jsonl"), e); err != nil {
			return e, err
		}
	}
	s.audit = append(s.audit, e)
	return e, nil
}

func (s *FileStore) ListAudit(_ context.Context, project string, afterSeq int64, limit int) ([]domain.AuditEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []domain.AuditEvent
	for _, a := range s.audit {
		if a.Seq > afterSeq && (project == "*" || a.ProjectID == project) {
			out = append(out, a)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *FileStore) ClaimIdempotency(_ context.Context, scope, key, inputHash, jobID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := scope + "|" + key
	if cur, ok := s.idem[k]; ok {
		if cur[0] != inputHash {
			return "", ErrConflict
		}
		return cur[1], nil
	}
	v := [2]string{inputHash, jobID}
	s.idem[k] = v
	return jobID, s.journal(journalRec{Op: "idem", ID: k, Idem: &v})
}

type backupDoc struct {
	Version int                  `json:"version"`
	Taken   time.Time            `json:"taken"`
	Objects []snapObj            `json:"objects"`
	Events  []domain.LedgerEvent `json:"events"`
	Audit   []domain.AuditEvent  `json:"audit"`
	Idem    map[string][2]string `json:"idempotency"`
	// IdemRows carries idempotency records with scope and key separated (PostgreSQL).
	IdemRows []idemRow `json:"idempotency_rows,omitempty"`
	// Checkpoint is the signed audit checkpoint the audit chain starts after (if pruned).
	Checkpoint *AuditCheckpoint `json:"audit_checkpoint,omitempty"`
	// Anchors are the signed audit head anchors (verified against the chain on restore).
	Anchors []AuditAnchor `json:"audit_anchors,omitempty"`
}

func (s *FileStore) Backup(_ context.Context, w io.Writer) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d := backupDoc{Version: 1, Taken: time.Now().UTC(), Audit: s.audit, Idem: s.idem, Anchors: s.anchors}
	if s.auditCP.Seq > 0 {
		cp := s.auditCP
		d.Checkpoint = &cp
	}
	for k, v := range s.objects {
		d.Objects = append(d.Objects, snapObj{k.kind, k.project, k.id, v})
	}
	sort.Slice(d.Objects, func(i, j int) bool { return d.Objects[i].Kind+d.Objects[i].ID < d.Objects[j].Kind+d.Objects[j].ID })
	for _, evs := range s.events {
		full, err := s.withBodies(evs)
		if err != nil {
			return err
		}
		d.Events = append(d.Events, full...)
	}
	sort.Slice(d.Events, func(i, j int) bool { return d.Events[i].Seq < d.Events[j].Seq })
	return json.NewEncoder(w).Encode(d)
}

func (s *FileStore) Restore(ctx context.Context, r io.Reader) error {
	d, err := decodeBackup(ctx, r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.objects = map[objKey]json.RawMessage{}
	s.events = map[string][]storedEvent{}
	s.byID = map[string]string{}
	s.byOffset = map[string]string{}
	s.seq = 0
	for _, o := range d.Objects {
		s.objects[objKey{o.Kind, o.Project, o.ID}] = o.Doc
	}
	for _, e := range d.Events {
		s.indexEvent(e, -1, 0)
	}
	s.audit = d.Audit
	s.auditCP = AuditCheckpoint{}
	if d.Checkpoint != nil {
		s.auditCP = *d.Checkpoint
	}
	s.anchors = append([]AuditAnchor(nil), d.Anchors...)
	// Pending outbox deliveries belong to the replaced state; ids keep increasing.
	s.outbox = nil
	s.idem = map[string][2]string{}
	for k, v := range d.Idem {
		s.idem[k] = v
	}
	for _, row := range d.IdemRows {
		s.idem[row.Scope+"|"+row.Key] = [2]string{row.InputHash, row.JobID}
	}
	if s.dir != "" {
		if err := s.rewriteEvents(); err != nil {
			return err
		}
		items := make([]any, len(s.audit))
		for i, a := range s.audit {
			items[i] = a
		}
		if err := replaceFile(filepath.Join(s.dir, "audit.jsonl"), func(f *os.File) error { return writeJSONL(f, items...) }); err != nil {
			return err
		}
	}
	return s.persist()
}

func (s *FileStore) Ping(context.Context) error { return nil }

// Close releases the data directory lock. The store must not be used afterwards.
func (s *FileStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := unlockDir(s.lock)
	s.lock = nil
	return err
}

// ensure slice pointer for List
var _ = reflect.TypeOf

// docProject reads the project_id of a document (job documents in the global namespace).
func docProject(raw json.RawMessage) string {
	var h struct {
		ProjectID string `json:"project_id"`
	}
	_ = json.Unmarshal(raw, &h)
	return h.ProjectID
}

func (s *FileStore) DeleteIdempotency(_ context.Context, jobIDs []string) (int, error) {
	if len(jobIDs) == 0 {
		return 0, nil
	}
	drop := make(map[string]bool, len(jobIDs))
	for _, j := range jobIDs {
		drop[j] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k, v := range s.idem {
		if drop[v[1]] {
			delete(s.idem, k)
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, s.persist()
}

func (s *FileStore) AuditCheckpoint(context.Context) (AuditCheckpoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.auditCP, nil
}

func (s *FileStore) PruneAudit(_ context.Context, cp AuditCheckpoint) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cp.Seq <= s.auditCP.Seq {
		return 0, fmt.Errorf("%w: checkpoint seq %d does not advance the current checkpoint (seq %d)", ErrConflict, cp.Seq, s.auditCP.Seq)
	}
	n := -1
	for i, a := range s.audit {
		if a.Seq == cp.Seq {
			if a.Hash != cp.Hash {
				return 0, fmt.Errorf("%w: checkpoint hash does not match audit event %d", ErrConflict, cp.Seq)
			}
			n = i + 1
			break
		}
	}
	if n < 0 {
		return 0, fmt.Errorf("%w: audit event %d not found", ErrNotFound, cp.Seq)
	}
	kept := append([]domain.AuditEvent(nil), s.audit[n:]...)
	old, oldAnchors := s.auditCP, s.anchors
	s.auditCP = cp
	s.anchors = nil
	for _, a := range oldAnchors {
		if a.Seq >= cp.Seq {
			s.anchors = append(s.anchors, a)
		}
	}
	// Checkpoint first, then the log: load drops events the checkpoint covers.
	if err := s.persist(); err != nil {
		s.auditCP, s.anchors = old, oldAnchors
		return 0, err
	}
	if err := s.rewriteAudit(kept); err != nil {
		// The checkpoint is durable and a reload drops the events it covers: keep memory in
		// line with that, so reads and backups do not carry events behind the checkpoint.
		s.audit = kept
		return 0, err
	}
	s.audit = kept
	return n, nil
}

func (s *FileStore) AuditHead(context.Context) (int64, string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if n := len(s.audit); n > 0 {
		return s.audit[n-1].Seq, s.audit[n-1].Hash, nil
	}
	return s.auditCP.Seq, s.auditCP.Hash, nil
}

func (s *FileStore) AppendAuditAnchor(_ context.Context, a AuditAnchor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var hash string
	found := false
	for i := len(s.audit) - 1; i >= 0; i-- {
		if s.audit[i].Seq == a.Seq {
			hash, found = s.audit[i].Hash, true
			break
		}
	}
	if err := checkAnchorTarget(a, hash, found, s.auditCP); err != nil {
		return err
	}
	s.anchors = append(s.anchors, a)
	if err := s.persist(); err != nil {
		s.anchors = s.anchors[:len(s.anchors)-1]
		return err
	}
	return nil
}

func (s *FileStore) ListAuditAnchors(context.Context) ([]AuditAnchor, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]AuditAnchor(nil), s.anchors...), nil
}

func (s *FileStore) RedactAudit(_ context.Context, seqs []int64) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	want := make(map[int64]bool, len(seqs))
	for _, q := range seqs {
		want[q] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := append([]domain.AuditEvent(nil), s.audit...)
	n := 0
	for i, a := range next {
		if want[a.Seq] && a.DetailDigest != "" && len(a.Detail) > 0 {
			next[i].Detail, next[i].Redacted = nil, true
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	if err := s.rewriteAudit(next); err != nil {
		return 0, err
	}
	s.audit = next
	return n, nil
}

func (s *FileStore) rewriteAudit(evs []domain.AuditEvent) error {
	if s.dir == "" {
		return nil
	}
	items := make([]any, len(evs))
	for i, a := range evs {
		items[i] = a
	}
	return replaceFile(filepath.Join(s.dir, "audit.jsonl"), func(f *os.File) error { return writeJSONL(f, items...) })
}

func (s *FileStore) ReadOutbox(_ context.Context, consumer string, limit int) ([]OutboxEvent, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	pos := s.outboxPos[consumer]
	out := []OutboxEvent{}
	for _, ev := range s.outbox {
		if ev.ID > pos {
			out = append(out, ev)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (s *FileStore) AckOutbox(_ context.Context, consumer string, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id <= s.outboxPos[consumer] {
		return nil
	}
	s.outboxPos[consumer] = id
	return s.persist()
}

func (s *FileStore) PruneOutbox(_ context.Context, before time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.outboxPos) == 0 {
		return 0, nil
	}
	low := int64(-1)
	for _, p := range s.outboxPos {
		if low < 0 || p < low {
			low = p
		}
	}
	kept := s.outbox[:0]
	n := 0
	for _, ev := range s.outbox {
		if ev.ID <= low && ev.CreatedAt.Before(before) {
			n++
			continue
		}
		kept = append(kept, ev)
	}
	s.outbox = kept
	if n == 0 {
		return 0, nil
	}
	return n, s.persist()
}
