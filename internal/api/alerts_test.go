package api_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Schedule alerts are pull-based: a cursor-paginated list, an SSE stream that resumes after
// Last-Event-ID, and Prometheus counters by project and severity (no business labels).
func TestScheduleAlertsAreServedByListStreamAndMetrics(t *testing.T) {
	svc, base, mint := setup(t)
	alice := client{t, base, mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "alerts"}, nil)
	pid := prj["id"].(string)
	// Three sanitized alert records, as the scheduler stores them (gapless ids per project).
	for i, sev := range []string{domain.SeverityInfo, domain.SeverityCritical, domain.SeverityWarning} {
		id := fmt.Sprintf("alr_%016d", i+1)
		a := domain.ScheduleAlert{ID: id, Seq: int64(i + 1), ProjectID: pid, ScheduleID: "sch_x", Status: domain.AlertCompleted, Severity: sev, RuleSetID: "rs_x",
			Rules: []domain.AlertRule{}, ByCategory: map[string]int{}, CreatedAt: time.Unix(int64(1000+i), 0)}
		if err := svc.Store.Create(context.Background(), storage.KScheduleAlert, pid, id, a); err != nil {
			t.Fatal(err)
		}
	}
	code, out, _ := alice.do("GET", "/v1/projects/"+pid+"/alerts?limit=2", nil, nil)
	if code != 200 || len(out["items"].([]any)) != 2 || out["next"] == "" {
		t.Fatalf("list: %d %v", code, out)
	}
	code, out, _ = alice.do("GET", "/v1/projects/"+pid+"/alerts?cursor="+out["next"].(string), nil, nil)
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("page 2: %d %v", code, out)
	}
	if code, _, _ := alice.do("GET", "/v1/projects/"+pid+"/alerts?severity=loud", nil, nil); code != 400 {
		t.Fatalf("bad severity: %d", code)
	}
	mallory := client{t, base, mint("mallory", false)}
	if code, _, _ := mallory.do("GET", "/v1/projects/"+pid+"/alerts", nil, nil); code != 403 && code != 404 {
		t.Fatalf("non-member: %d", code)
	}

	// SSE resumes after the first alert id.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/v1/projects/"+pid+"/alerts/stream", nil)
	req.Header.Set("Authorization", "Bearer "+alice.token)
	req.Header.Set("Last-Event-ID", "alr_0000000000000001")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	var ids []string
	for sc.Scan() && len(ids) < 2 {
		if l := sc.Text(); strings.HasPrefix(l, "id: ") {
			ids = append(ids, strings.TrimPrefix(l, "id: "))
		}
	}
	if len(ids) != 2 || ids[0] != "alr_0000000000000002" || ids[1] != "alr_0000000000000003" {
		t.Fatalf("stream ids: %v", ids)
	}
	cancel()

	// Project-labelled series need an administrator (or the metrics token) on the API listener.
	mreq, _ := http.NewRequest(http.MethodGet, base+"/metrics", nil)
	mreq.Header.Set("Authorization", "Bearer "+mint("root", true))
	mresp, err := http.DefaultClient.Do(mreq)
	if err != nil {
		t.Fatal(err)
	}
	defer mresp.Body.Close()
	body, _ := io.ReadAll(mresp.Body)
	for _, want := range []string{
		`sf_schedule_alerts_total{project="` + pid + `",severity="critical"} 1`,
		`sf_schedule_alerts_total{project="` + pid + `",severity="info"} 1`,
		`sf_schedule_alerts_total{project="` + pid + `",severity="warning"} 1`,
	} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("metrics miss %s", want)
		}
	}
}
