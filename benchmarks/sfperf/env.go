package main

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/stateforensics/stateforensics/internal/engine"
)

// envProfile describes the machine a measurement ran on. It carries no host name, user or
// path: CPU and memory figures, toolchain versions and the source commit only.
type envProfile struct {
	GOOS          string `json:"goos"`
	GOARCH        string `json:"goarch"`
	CPUs          int    `json:"cpus_visible"`
	CPULimit      string `json:"cgroup_cpu_limit"`
	CPUModel      string `json:"cpu_model"`
	MemTotalBytes int64  `json:"host_memory_bytes"`
	MemLimit      string `json:"cgroup_memory_limit"`
	Kernel        string `json:"kernel"`
	Go            string `json:"go"`
	Engine        string `json:"engine_version"`
	Commit        string `json:"commit"`
	GoImage       string `json:"go_image"`
	RustImage     string `json:"rust_image"`
	Store         string `json:"metadata_store"`
	// Load average (1/5/15 min) when the run started: other work on the host shares the CPUs.
	LoadAvgStart string `json:"loadavg_at_start"`
}

func readFile(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func environment() envProfile {
	e := envProfile{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, CPUs: runtime.NumCPU(), Go: runtime.Version(),
		Commit: orUnknown(os.Getenv("SF_COMMIT")), GoImage: orUnknown(os.Getenv("SF_GO_IMAGE")), RustImage: orUnknown(os.Getenv("SF_RUST_IMAGE")),
		Kernel: orUnknown(readFile("/proc/sys/kernel/osrelease")), Store: "file (local personal mode)"}
	if f := strings.Fields(readFile("/proc/loadavg")); len(f) >= 3 {
		e.LoadAvgStart = strings.Join(f[:3], " ")
	}
	e.LoadAvgStart = orUnknown(e.LoadAvgStart)
	for _, line := range strings.Split(readFile("/proc/cpuinfo"), "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
			e.CPUModel = strings.TrimSpace(v)
			break
		}
	}
	e.CPUModel = orUnknown(e.CPUModel)
	for _, line := range strings.Split(readFile("/proc/meminfo"), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				kb, _ := strconv.ParseInt(f[1], 10, 64)
				e.MemTotalBytes = kb * 1024
			}
		}
	}
	// cgroup v2: "max 100000" or "<quota> <period>".
	e.CPULimit = "none"
	if f := strings.Fields(readFile("/sys/fs/cgroup/cpu.max")); len(f) == 2 && f[0] != "max" {
		q, _ := strconv.ParseFloat(f[0], 64)
		p, _ := strconv.ParseFloat(f[1], 64)
		if p > 0 {
			e.CPULimit = strconv.FormatFloat(q/p, 'f', 2, 64) + " CPUs"
		}
	}
	e.MemLimit = "none"
	if m := readFile("/sys/fs/cgroup/memory.max"); m != "" && m != "max" {
		if n, err := strconv.ParseInt(m, 10, 64); err == nil {
			e.MemLimit = strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) + " GiB"
		}
	}
	if v, err := engine.New().Version(context.Background()); err == nil {
		e.Engine = v
	}
	e.Engine = orUnknown(e.Engine)
	return e
}
