package daemon

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/stateforensics/stateforensics/internal/analytics"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Analytics keeps the optional ClickHouse index in step with the metadata store: every
// interval it appends new ledger events and re-sends finding states for each project; every
// SF_CLICKHOUSE_REBUILD_HOURS (default 24) it rebuilds each project from the store, which
// carries retention purges into the index, and it drops projects that no longer exist. A lease
// makes one worker of the cluster do it at a time.
func Analytics(ctx context.Context, svc *service.Service, ch *analytics.ClickHouse, interval time.Duration) {
	host, _ := os.Hostname()
	owner := "analytics-" + host + "-" + domain.NewID("exe")
	rebuildEvery := time.Duration(EnvInt("SF_CLICKHOUSE_REBUILD_HOURS", 24)) * time.Hour
	var lastRebuild time.Time
	ready := false
	every(ctx, interval, func() {
		if ok, err := svc.Store.AcquireLease(ctx, "analytics:clickhouse", owner, 2*interval+time.Minute); err != nil || !ok {
			return
		}
		if !ready {
			if err := ch.EnsureSchema(ctx); err != nil {
				slog.Warn("clickhouse schema", "err", err)
				return
			}
			ready = true
		}
		rebuild := time.Since(lastRebuild) >= rebuildEvery
		st, err := SyncAnalytics(ctx, svc.Store, ch, rebuild)
		if err != nil {
			slog.Warn("clickhouse sync", "err", err)
			return
		}
		if rebuild {
			lastRebuild = time.Now()
		}
		slog.Info("clickhouse sync", "projects", st.Projects, "events", st.Events, "findings", st.Findings, "rebuilt", rebuild, "dropped", st.Dropped)
	})
}

// AnalyticsStats summarises one sync pass.
type AnalyticsStats struct {
	Projects, Events, Findings, Dropped int
}

// SyncAnalytics runs one pass over every project (rebuild: re-derive each project and drop
// projects the store no longer has).
func SyncAnalytics(ctx context.Context, st storage.Store, ch *analytics.ClickHouse, rebuild bool) (AnalyticsStats, error) {
	var out AnalyticsStats
	var ids []string
	q := storage.ListQuery{Limit: 1000}
	for {
		var page []domain.Project
		next, err := st.List(ctx, storage.KProject, "*", q, &page)
		if err != nil {
			return out, err
		}
		for _, p := range page {
			ids = append(ids, p.ID)
		}
		if next == "" {
			break
		}
		q.After = next
	}
	version := uint64(time.Now().UnixNano())
	for _, id := range ids {
		var ev, fi int
		var err error
		if rebuild {
			ev, fi, err = ch.Rebuild(ctx, st, id)
		} else {
			if ev, err = ch.SyncEvents(ctx, st, id); err == nil {
				fi, err = ch.SyncFindings(ctx, st, id, version)
			}
		}
		if err != nil {
			return out, err
		}
		out.Projects++
		out.Events += ev
		out.Findings += fi
	}
	if rebuild {
		indexed, err := ch.Projects(ctx)
		if err != nil {
			return out, err
		}
		for _, p := range indexed {
			if !slices.Contains(ids, p) {
				if err := ch.DeleteProject(ctx, p); err != nil {
					return out, err
				}
				out.Dropped++
			}
		}
	}
	return out, nil
}
