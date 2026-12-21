// Command sfperf measures the performance targets of the technical specification
// (SF-NFR-01, SF-NFR-04, SF-NFR-16) through the real service layer, the sf-engine binary and
// the REST handler. Data is synthetic and generated from fixed seeds; no network and no real
// systems are used. Every run writes a measured artifact (JSON + Markdown) with the
// environment profile it ran on.
//
//	go run ./benchmarks/sfperf scale   [-rows 1000000] [-out benchmarks/results]
//	go run ./benchmarks/sfperf latency [-background 100000] [-iterations 30] [-batch 100]
//	go run ./benchmarks/sfperf api     [-clients 50] [-duration 60s]
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: sfperf scale|latency|api [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "scale":
		err = runScale(os.Args[2:])
	case "latency":
		err = runLatency(os.Args[2:])
	case "api":
		err = runAPI(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "sfperf:", err)
		os.Exit(1)
	}
}

// bench is one isolated local installation: file metadata store, CAS and engine in a
// temporary directory on the container's local disk.
type bench struct {
	dir string
	st  storage.Store
	svc *service.Service
}

func newBench() (*bench, error) {
	dir, err := os.MkdirTemp("", "sfperf-")
	if err != nil {
		return nil, err
	}
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		return nil, err
	}
	svc := service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir, AllowSelfApproval: true})
	svc.Jobs.Inline = true
	return &bench{dir: dir, st: st, svc: svc}, nil
}

func (b *bench) Close() {
	_ = b.st.Close()
	_ = os.RemoveAll(b.dir)
}

func as(sub string) context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: sub, Kind: "user"})
}

// stats are latency percentiles in milliseconds (nearest-rank).
type stats struct {
	N    int     `json:"n"`
	Min  float64 `json:"min_ms"`
	P50  float64 `json:"p50_ms"`
	P90  float64 `json:"p90_ms"`
	P95  float64 `json:"p95_ms"`
	P99  float64 `json:"p99_ms"`
	Max  float64 `json:"max_ms"`
	Mean float64 `json:"mean_ms"`
}

func percentiles(ds []time.Duration) stats {
	if len(ds) == 0 {
		return stats{}
	}
	ms := make([]float64, len(ds))
	sum := 0.0
	for i, d := range ds {
		ms[i] = float64(d.Microseconds()) / 1000
		sum += ms[i]
	}
	sort.Float64s(ms)
	at := func(p float64) float64 {
		k := int(math.Ceil(p*float64(len(ms)))) - 1
		return ms[max(0, min(k, len(ms)-1))]
	}
	r := func(v float64) float64 { return math.Round(v*100) / 100 }
	return stats{N: len(ms), Min: r(ms[0]), P50: r(at(0.50)), P90: r(at(0.90)), P95: r(at(0.95)), P99: r(at(0.99)), Max: r(ms[len(ms)-1]), Mean: r(sum / float64(len(ms)))}
}

func verdict(ok bool) string {
	if ok {
		return "MEASURED_MET"
	}
	return "MEASURED_MISSED"
}

// writeArtifact writes <out>/<name>-<UTC timestamp>.json and .md and returns the JSON path.
func writeArtifact(out, name string, doc map[string]any, md string) (string, error) {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	doc["status"] = "MEASURED"
	doc["generated_at"] = time.Now().UTC().Format(time.RFC3339)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	base := filepath.Join(out, name+"-"+stamp)
	if err := os.WriteFile(base+".json", append(b, '\n'), 0o644); err != nil {
		return "", err
	}
	if err := os.WriteFile(base+".md", []byte(md), 0o644); err != nil {
		return "", err
	}
	fmt.Println(md)
	fmt.Println("artifact:", base+".json")
	return base + ".json", nil
}

func envMarkdown(e envProfile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Environment: %s/%s, %d logical CPUs visible (cgroup CPU limit: %s), CPU model %q, host memory %.1f GiB (cgroup memory limit: %s), load average at start %s, %s, engine %s, commit %s, images %s / %s.\n",
		e.GOOS, e.GOARCH, e.CPUs, e.CPULimit, e.CPUModel, float64(e.MemTotalBytes)/(1<<30), e.MemLimit, e.LoadAvgStart, e.Go, e.Engine, e.Commit, e.GoImage, e.RustImage)
	return b.String()
}
