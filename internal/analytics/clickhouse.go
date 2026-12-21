// Package analytics keeps an optional ClickHouse index of ledger events and findings for the
// team profile (spec §2 storage, §17: ClickHouse is a derived, rebuildable index for fast
// scans, never the metadata source of truth). Every row carries its project id and every query
// filters by it through a bound parameter, so one tenant's scan never reads another's rows.
// The index is rebuilt from the metadata store on a schedule, which also carries retention
// purges and deleted projects into it.
package analytics

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// ClickHouse talks to the ClickHouse HTTP interface. Credentials are sent as headers, never
// in the URL.
type ClickHouse struct {
	Endpoint string // http://clickhouse:8123
	Database string
	User     string
	Password string
	HTTP     *http.Client
	// BatchSize is the number of ledger events per insert (default 5000).
	BatchSize int
}

// FromEnv returns the configured index, or nil when SF_CLICKHOUSE_URL is unset.
func FromEnv() *ClickHouse {
	ep := os.Getenv("SF_CLICKHOUSE_URL")
	if ep == "" {
		return nil
	}
	db := os.Getenv("SF_CLICKHOUSE_DATABASE")
	if db == "" {
		db = "stateforensics"
	}
	return &ClickHouse{Endpoint: ep, Database: db, User: os.Getenv("SF_CLICKHOUSE_USER"), Password: os.Getenv("SF_CLICKHOUSE_PASSWORD")}
}

var identRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,62}$`)

func (c *ClickHouse) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (c *ClickHouse) db() (string, error) {
	if !identRe.MatchString(c.Database) {
		return "", fmt.Errorf("clickhouse database name %q is not a plain identifier", c.Database)
	}
	return c.Database, nil
}

// do runs one statement. Values are passed as ClickHouse query parameters ({name:Type} in
// the statement, param_name in the request), never spliced into SQL.
func (c *ClickHouse) do(ctx context.Context, query string, params map[string]string, body io.Reader) ([]byte, error) {
	u, err := url.Parse(strings.TrimRight(c.Endpoint, "/") + "/")
	if err != nil {
		return nil, fmt.Errorf("clickhouse endpoint: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("clickhouse endpoint must be http(s), got %q", u.Scheme)
	}
	if u.User != nil {
		return nil, errors.New("clickhouse endpoint must not embed credentials; use SF_CLICKHOUSE_USER/SF_CLICKHOUSE_PASSWORD")
	}
	q := u.Query()
	q.Set("query", query)
	for k, v := range params {
		q.Set("param_"+k, v)
	}
	u.RawQuery = q.Encode()
	if body == nil {
		body = http.NoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), body)
	if err != nil {
		return nil, err
	}
	if c.User != "" {
		req.Header.Set("X-ClickHouse-User", c.User)
		req.Header.Set("X-ClickHouse-Key", c.Password)
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return nil, fmt.Errorf("clickhouse: HTTP %d: %s", resp.StatusCode, msg)
	}
	return out, nil
}

// EnsureSchema creates the database and tables if needed (idempotent).
func (c *ClickHouse) EnsureSchema(ctx context.Context) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	for _, stmt := range []string{
		"CREATE DATABASE IF NOT EXISTS " + db,
		// One row per accepted ledger event; seq is the metadata store sequence, so a re-sent
		// block collapses on merge and FINAL reads never count it twice.
		"CREATE TABLE IF NOT EXISTS " + db + ".sf_events (project_id String, source String, partition String, offset String, event_id String, entity_type LowCardinality(String), observed_time String, batch_id String, seq Int64, content_digest String, event String) ENGINE = ReplacingMergeTree ORDER BY (project_id, seq)",
		// Latest known state of each finding (no evidence body): newest sync version wins.
		"CREATE TABLE IF NOT EXISTS " + db + ".sf_findings (project_id String, id String, reconciliation_id String, category LowCardinality(String), status LowCardinality(String), entity_type LowCardinality(String), rule_id String, severity LowCardinality(String), revision Int64, superseded UInt8, created_at DateTime64(3, 'UTC'), version UInt64) ENGINE = ReplacingMergeTree(version) ORDER BY (project_id, id)",
	} {
		if _, err := c.do(ctx, stmt, nil, nil); err != nil {
			return err
		}
	}
	return nil
}

func (c *ClickHouse) scalar(ctx context.Context, query string, params map[string]string) (int64, error) {
	out, err := c.do(ctx, query+" FORMAT TabSeparated", params, nil)
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(out))
	if s == "" || s == "\\N" {
		return 0, nil
	}
	return strconv.ParseInt(s, 10, 64)
}

type eventRow struct {
	ProjectID     string `json:"project_id"`
	Source        string `json:"source"`
	Partition     string `json:"partition"`
	Offset        string `json:"offset"`
	EventID       string `json:"event_id"`
	EntityType    string `json:"entity_type"`
	ObservedTime  string `json:"observed_time"`
	BatchID       string `json:"batch_id"`
	Seq           int64  `json:"seq"`
	ContentDigest string `json:"content_digest"`
	Event         string `json:"event"`
}

// SyncEvents appends the project's ledger events newer than the highest sequence already in
// the index. It returns the number of events sent.
func (c *ClickHouse) SyncEvents(ctx context.Context, st storage.Store, project string) (int, error) {
	db, err := c.db()
	if err != nil {
		return 0, err
	}
	after, err := c.scalar(ctx, "SELECT max(seq) FROM "+db+".sf_events WHERE project_id = {p:String}", map[string]string{"p": project})
	if err != nil {
		return 0, err
	}
	n := c.BatchSize
	if n <= 0 {
		n = 5000
	}
	sent := 0
	for {
		evs, err := st.ListEvents(ctx, project, storage.EventFilter{AfterSeq: after, Limit: n})
		if err != nil {
			return sent, err
		}
		if len(evs) == 0 {
			return sent, nil
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		for _, e := range evs {
			if err := enc.Encode(eventRow{ProjectID: project, Source: e.Source, Partition: e.Partition, Offset: e.Offset, EventID: e.EventID, EntityType: e.EntityType,
				ObservedTime: e.ObservedTime, BatchID: e.BatchID, Seq: e.Seq, ContentDigest: e.ContentDigest, Event: string(e.Event)}); err != nil {
				return sent, err
			}
		}
		if _, err := c.do(ctx, "INSERT INTO "+db+".sf_events FORMAT JSONEachRow", nil, &buf); err != nil {
			return sent, err
		}
		sent += len(evs)
		after = evs[len(evs)-1].Seq
		if len(evs) < n {
			return sent, nil
		}
	}
}

type findingRow struct {
	ProjectID        string `json:"project_id"`
	ID               string `json:"id"`
	ReconciliationID string `json:"reconciliation_id"`
	Category         string `json:"category"`
	Status           string `json:"status"`
	EntityType       string `json:"entity_type"`
	RuleID           string `json:"rule_id"`
	Severity         string `json:"severity"`
	Revision         int    `json:"revision"`
	Superseded       uint8  `json:"superseded"`
	CreatedAt        string `json:"created_at"`
	Version          uint64 `json:"version"`
}

// SyncFindings writes the current state of every finding of the project (status, review and
// supersession change in place, so all are re-sent; the newest version wins on merge).
func (c *ClickHouse) SyncFindings(ctx context.Context, st storage.Store, project string, version uint64) (int, error) {
	db, err := c.db()
	if err != nil {
		return 0, err
	}
	q := storage.ListQuery{Limit: 1000}
	sent := 0
	for {
		var page []domain.FindingRecord
		next, err := st.List(ctx, storage.KFinding, project, q, &page)
		if err != nil {
			return sent, err
		}
		if len(page) > 0 {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			for _, f := range page {
				sup := uint8(0)
				if f.Superseded {
					sup = 1
				}
				_ = enc.Encode(findingRow{ProjectID: project, ID: f.ID, ReconciliationID: f.ReconciliationID, Category: f.Category, Status: f.Status, EntityType: f.EntityType,
					RuleID: f.RuleID, Severity: f.Severity, Revision: f.Revision, Superseded: sup, CreatedAt: f.CreatedAt.UTC().Format("2006-01-02 15:04:05.000"), Version: version})
			}
			if _, err := c.do(ctx, "INSERT INTO "+db+".sf_findings FORMAT JSONEachRow", nil, &buf); err != nil {
				return sent, err
			}
			sent += len(page)
		}
		if next == "" {
			return sent, nil
		}
		q.After = next
	}
}

// DeleteProject removes every row of the project from the index.
func (c *ClickHouse) DeleteProject(ctx context.Context, project string) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	for _, t := range []string{"sf_events", "sf_findings"} {
		if _, err := c.do(ctx, "DELETE FROM "+db+"."+t+" WHERE project_id = {p:String}", map[string]string{"p": project}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Rebuild drops the project's rows and re-derives them from the metadata store.
func (c *ClickHouse) Rebuild(ctx context.Context, st storage.Store, project string) (events, findings int, err error) {
	if err := c.DeleteProject(ctx, project); err != nil {
		return 0, 0, err
	}
	if events, err = c.SyncEvents(ctx, st, project); err != nil {
		return events, 0, err
	}
	findings, err = c.SyncFindings(ctx, st, project, uint64(time.Now().UnixNano()))
	return events, findings, err
}

// EventCounts returns the indexed event count per source of one project.
func (c *ClickHouse) EventCounts(ctx context.Context, project string) (map[string]int64, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	out, err := c.do(ctx, "SELECT source, count() FROM "+db+".sf_events FINAL WHERE project_id = {p:String} GROUP BY source ORDER BY source FORMAT TabSeparated", map[string]string{"p": project}, nil)
	if err != nil {
		return nil, err
	}
	res := map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		src, n, ok := strings.Cut(sc.Text(), "\t")
		if !ok {
			continue
		}
		v, err := strconv.ParseInt(n, 10, 64)
		if err != nil {
			return nil, err
		}
		res[src] = v
	}
	return res, sc.Err()
}

// FindingCounts returns the indexed count of current (not superseded) findings per status.
func (c *ClickHouse) FindingCounts(ctx context.Context, project string) (map[string]int64, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	out, err := c.do(ctx, "SELECT status, count() FROM "+db+".sf_findings FINAL WHERE project_id = {p:String} AND superseded = 0 GROUP BY status ORDER BY status FORMAT TabSeparated", map[string]string{"p": project}, nil)
	if err != nil {
		return nil, err
	}
	res := map[string]int64{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if st, n, ok := strings.Cut(line, "\t"); ok {
			v, _ := strconv.ParseInt(n, 10, 64)
			res[st] = v
		}
	}
	return res, nil
}

// Projects lists the project ids present in the index.
func (c *ClickHouse) Projects(ctx context.Context) ([]string, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	out, err := c.do(ctx, "SELECT DISTINCT project_id FROM (SELECT project_id FROM "+db+".sf_events UNION ALL SELECT project_id FROM "+db+".sf_findings) ORDER BY project_id FORMAT TabSeparated", nil, nil)
	if err != nil {
		return nil, err
	}
	var res []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if l != "" {
			res = append(res, l)
		}
	}
	return res, nil
}
