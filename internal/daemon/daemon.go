// Package daemon holds the long-running loops shared by the API (embedded mode), worker and
// connector binaries: job execution, lease reaping, signed schedules, retention and polling
// of streaming sources.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func Env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func EnvInt(k string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(k)); err == nil && n > 0 {
		return n
	}
	return def
}

// Worker runs jobs and maintenance until ctx is cancelled, then drains gracefully.
func Worker(ctx context.Context, svc *service.Service, owner string, concurrency int) {
	go every(ctx, 15*time.Second, func() {
		if n := svc.Jobs.Reap(ctx); n > 0 {
			slog.Info("reaped expired job leases", "count", n)
		}
	})
	go every(ctx, 30*time.Second, func() {
		if n := svc.TickSchedules(ctx); n > 0 {
			slog.Info("scheduled reconciliations submitted", "count", n)
		}
	})
	go every(ctx, time.Hour, func() { slog.Info("retention purge", "removed", svc.PurgeExpired(ctx)) })
	svc.Jobs.Run(ctx, owner, concurrency)
}

// Connector submits an ingest job for every streaming source each interval (see pollStreaming).
// Idempotency keys are bucketed per interval so restarts do not double-submit.
func Connector(ctx context.Context, svc *service.Service, interval time.Duration) {
	every(ctx, interval, func() { pollStreaming(ctx, svc, interval) })
}

// pollStreaming submits one ingest job per approved streaming source across all projects,
// paging through the whole source list. It returns the ids of the sources it polled. A
// source is polled in the STREAMING state, and a streaming adapter (CDC, Kafka, RabbitMQ) also
// when its last run failed or found a gap: one transient error or quarantined record must not
// end ingestion, and the next good read recovers the source.
//
// A source whose previous ingest job is still queued or running is skipped: overlapping reads
// of one source would fetch the same records twice and race on its checkpoint.
func pollStreaming(ctx context.Context, svc *service.Service, interval time.Duration) []string {
	var polled []string
	bucket := time.Now().Unix() / int64(interval.Seconds())
	busy := ingestInFlight(ctx, svc)
	for _, state := range []string{domain.SrcStreaming, domain.SrcFailed, domain.SrcGapDetected} {
		q := storage.ListQuery{Where: map[string]any{"state": state, "approved": true}, Limit: 1000}
		for {
			var page []domain.Source
			next, err := svc.Store.List(ctx, storage.KSource, "*", q, &page)
			if err != nil {
				slog.Error("list sources", "err", err)
				return polled
			}
			for _, src := range page {
				if src.State != state || !src.Approved || src.Revoked {
					continue
				}
				if state != domain.SrcStreaming && !service.IsStreamingAdapter(src.Spec.Adapter) {
					continue
				}
				if busy[src.ProjectID+"/"+src.ID] {
					continue
				}
				polled = append(polled, src.ID)
				actor := auth.With(ctx, &auth.Principal{Subject: orDefault(src.ApprovedBy, "svc:connector"), Kind: "service"})
				key := fmt.Sprintf("stream-%s-%d", src.ID, bucket)
				if _, err := svc.Jobs.Submit(actor, src.ProjectID, "ingest", map[string]any{"source_id": src.ID, "max_pages": 16}, key); err != nil {
					slog.Warn("stream poll", "source", src.ID, "err", service.AsError(err).Message)
				}
			}
			if next == "" {
				break
			}
			q.After = next
		}
	}
	return polled
}

// ingestInFlight returns project/source keys with an ingest job queued or running.
func ingestInFlight(ctx context.Context, svc *service.Service) map[string]bool {
	busy := map[string]bool{}
	for _, state := range []string{domain.JobQueued, domain.JobRunning} {
		q := storage.ListQuery{Where: map[string]any{"kind": "ingest", "state": state}, Limit: 1000}
		for {
			var jobs []domain.Job
			next, err := svc.Store.List(ctx, storage.KJob, storage.GlobalProject, q, &jobs)
			if err != nil {
				break
			}
			for _, j := range jobs {
				var in struct {
					SourceID string `json:"source_id"`
				}
				if json.Unmarshal(j.Input, &in) == nil && in.SourceID != "" {
					busy[j.ProjectID+"/"+in.SourceID] = true
				}
			}
			if next == "" {
				break
			}
			q.After = next
		}
	}
	return busy
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

func every(ctx context.Context, d time.Duration, f func()) {
	t := time.NewTicker(d)
	defer t.Stop()
	f()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f()
		}
	}
}

// bootstrapMarker records, in the shared metadata store, that the bootstrap admin token was
// issued. Replicas and restarts (each pod may have its own ephemeral data directory) consult
// it instead of the local token file, so the token is minted exactly once per installation.
type bootstrapMarker struct {
	ID       string    `json:"id"`
	Subject  string    `json:"subject"`
	TokenID  string    `json:"token_id"`
	IssuedAt time.Time `json:"issued_at"`
}

const bootstrapMarkerID = "admin-token"

// BootstrapAdmin issues a one-time admin token into DataDir/bootstrap-admin.token (0600)
// unless one was already issued for this installation. The token is never logged.
func BootstrapAdmin(ctx context.Context, svc *service.Service, dataDir, subject string) error {
	if subject == "" {
		return nil
	}
	p := filepath.Join(dataDir, "bootstrap-admin.token")
	if _, err := os.Stat(p); err == nil {
		return nil
	}
	m := bootstrapMarker{ID: bootstrapMarkerID, Subject: subject, IssuedAt: time.Now().UTC()}
	if err := svc.Store.Create(ctx, storage.KBootstrap, storage.GlobalProject, bootstrapMarkerID, m); err != nil {
		if errors.Is(err, storage.ErrConflict) {
			var cur bootstrapMarker
			_ = svc.Store.Get(ctx, storage.KBootstrap, storage.GlobalProject, bootstrapMarkerID, &cur)
			slog.Info("bootstrap admin token already issued; if its file is lost, revoke it and issue a new admin token", "subject", cur.Subject, "token_id", cur.TokenID)
			return nil
		}
		return err
	}
	tok, t, err := auth.IssueToken(ctx, svc.Store, subject, []string{"admin"}, nil, 90*24*time.Hour)
	if err != nil {
		_ = svc.Store.Delete(ctx, storage.KBootstrap, storage.GlobalProject, bootstrapMarkerID)
		return err
	}
	var cur bootstrapMarker
	_ = svc.Store.Update(ctx, storage.KBootstrap, storage.GlobalProject, bootstrapMarkerID, &cur, func() error { cur.TokenID = t.ID; return nil })
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil {
		return err
	}
	slog.Info("bootstrap admin token written", "subject", subject, "file", p, "token_id", t.ID)
	return nil
}
