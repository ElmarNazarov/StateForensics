package telemetry_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// The alert rules and the Grafana dashboard under deploy/observability are written by hand;
// these tests keep them consistent with the metric catalogue, so a renamed or dropped metric
// cannot leave a silent alert or an empty panel behind (SF-FR-38, §17.3).

const observabilityDir = "../../deploy/observability"

var metricRef = regexp.MustCompile(`\bsf_[a-z0-9_]+`)

// catalogued reports whether a series name used in PromQL belongs to a catalogued metric
// (histograms are queried through their _bucket, _sum and _count series).
func catalogued(series string) bool {
	if _, ok := telemetry.Spec(series); ok {
		return true
	}
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(series, suf); ok {
			if s, ok := telemetry.Spec(base); ok && s.Type == telemetry.Histogram {
				return true
			}
		}
	}
	return false
}

func baseMetric(series string) string {
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if base, ok := strings.CutSuffix(series, suf); ok {
			if _, ok := telemetry.Spec(base); ok {
				return base
			}
		}
	}
	return series
}

type ruleFile struct {
	Groups []struct {
		Name  string `json:"name"`
		Rules []struct {
			Alert       string            `json:"alert"`
			Expr        string            `json:"expr"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"rules"`
	} `json:"groups"`
}

func TestAlertRulesUseCataloguedMetricsAndCoverAlertTopics(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(observabilityDir, "prometheus", "alerts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var rf ruleFile
	if err := yaml.Unmarshal(raw, &rf); err != nil {
		t.Fatal(err)
	}
	topics := map[string]bool{}
	n := 0
	for _, g := range rf.Groups {
		for _, r := range g.Rules {
			n++
			if r.Alert == "" || strings.TrimSpace(r.Expr) == "" {
				t.Errorf("group %s: rule without alert name or expression", g.Name)
				continue
			}
			if !slices.Contains([]string{"critical", "warning", "info"}, r.Labels["severity"]) {
				t.Errorf("%s: severity %q", r.Alert, r.Labels["severity"])
			}
			if r.Annotations["summary"] == "" || r.Annotations["description"] == "" {
				t.Errorf("%s: summary and description annotations required", r.Alert)
			}
			topics[r.Labels["topic"]] = true
			for _, m := range metricRef.FindAllString(r.Expr, -1) {
				if !catalogued(m) {
					t.Errorf("%s uses %s, which is not in the metric catalogue", r.Alert, m)
				}
			}
		}
	}
	if n == 0 {
		t.Fatal("no alert rules")
	}
	// Alert topics of §17.3 and the operations profile: backlog, lease expiry, data gaps,
	// resource limits, provider failures, cleanup and backup; plus clock skew.
	for _, want := range []string{"backlog", "lease-expiry", "data-gap", "resource-limits", "provider-failures", "cleanup", "backup", "clock", "availability"} {
		if !topics[want] {
			t.Errorf("no alert rule for topic %q", want)
		}
	}
}

type dashboard struct {
	UID    string `json:"uid"`
	Title  string `json:"title"`
	Panels []struct {
		Type    string `json:"type"`
		Title   string `json:"title"`
		Targets []struct {
			Expr string `json:"expr"`
		} `json:"targets"`
	} `json:"panels"`
}

func TestDashboardPanelsUseCataloguedMetricsAndShowEveryMetric(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(observabilityDir, "grafana", "stateforensics-overview.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d dashboard
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if d.UID == "" || d.Title == "" {
		t.Fatal("dashboard needs a uid and a title")
	}
	shown := map[string]bool{}
	for _, p := range d.Panels {
		if p.Type == "row" {
			continue
		}
		if len(p.Targets) == 0 {
			t.Errorf("panel %q has no query", p.Title)
		}
		for _, tg := range p.Targets {
			for _, m := range metricRef.FindAllString(tg.Expr, -1) {
				if !catalogued(m) {
					t.Errorf("panel %q uses %s, which is not in the metric catalogue", p.Title, m)
				}
				shown[baseMetric(m)] = true
			}
		}
	}
	for _, s := range telemetry.Catalog {
		if !shown[s.Name] {
			t.Errorf("catalogued metric %s is on no dashboard panel", s.Name)
		}
	}
	// Lab panels must keep the environment="lab" selector: lab results are never live.
	for _, p := range d.Panels {
		for _, tg := range p.Targets {
			if strings.Contains(tg.Expr, "sf_lab_") && !strings.Contains(tg.Expr, `environment="lab"`) {
				t.Errorf("panel %q queries lab metrics without environment=\"lab\"", p.Title)
			}
		}
	}
}
