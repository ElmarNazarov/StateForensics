package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// WasmRunner executes plugins as WebAssembly (WASI preview1 command modules) inside the
// wazero runtime, in process and without cgo. The sandbox is defined by what the host does
// not provide:
//
//   - no filesystem: no directory is pre-opened, so every path lookup fails;
//   - no network: no socket is pre-opened and no host module other than WASI preview1 may be
//     imported (a module importing anything else is refused before it runs);
//   - no environment: no environment variables, a single fixed argv[0];
//   - deterministic: the wall clock is fixed (2000-01-01T00:00:00Z plus virtual time), the
//     monotonic clock advances only by a fixed step per read and by requested sleeps, sleeps
//     return immediately, and the random source is a fixed sha256 counter stream, so the same
//     artifact and input always produce the same output;
//   - memory: linear memory is capped at Limits.MemoryMB (memory.grow fails beyond it);
//   - CPU and time: the guest is single-threaded, so its CPU time never exceeds its wall time;
//     the run is interrupted at min(TimeoutMs, CPUMs) of wall-clock time;
//   - output: stdout is capped at Limits.OutputBytes, stderr is truncated at 64 KiB and never
//     returned to callers.
//
// Every run gets a fresh module instance (its own linear memory, stdio and clocks) that is
// closed before Exec returns, so nothing survives between runs. Compiled code is kept per
// memory limit and artifact digest, so a plugin is compiled once per process.
type WasmRunner struct {
	mu       sync.Mutex
	runtimes map[int]*wasmRuntime
}

type wasmRuntime struct {
	rt       wazero.Runtime
	compiled map[[32]byte]wazero.CompiledModule
}

// maxCompiled bounds the compiled modules kept per runtime (approved artifacts are few).
const maxCompiled = 64

func (r *WasmRunner) Name() string { return "wasm" }

const (
	stderrCap = 64 << 10
	// clockStep is how far the virtual monotonic clock advances on every read.
	clockStep = int64(time.Microsecond)
)

// sandboxEpoch is the fixed wall-clock origin every run observes.
var sandboxEpoch = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).UnixNano()

// module returns the compiled module for the artifact under a runtime with the memory limit,
// compiling and checking it on first use.
func (r *WasmRunner) module(ctx context.Context, memMB int, bin []byte) (wazero.Runtime, wazero.CompiledModule, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runtimes == nil {
		r.runtimes = map[int]*wasmRuntime{}
	}
	wr := r.runtimes[memMB]
	if wr == nil {
		rt := wazero.NewRuntimeWithConfig(context.Background(), wazero.NewRuntimeConfig().
			WithCloseOnContextDone(true).
			WithMemoryLimitPages(uint32(memMB)*16)) // 64 KiB pages
		if _, err := wasi_snapshot_preview1.Instantiate(context.Background(), rt); err != nil {
			_ = rt.Close(context.Background())
			return nil, nil, errf(CodeSandbox, "WASI host module: %v", err)
		}
		wr = &wasmRuntime{rt: rt, compiled: map[[32]byte]wazero.CompiledModule{}}
		r.runtimes[memMB] = wr
	}
	key := sha256.Sum256(bin)
	if cm, ok := wr.compiled[key]; ok {
		return wr.rt, cm, nil
	}
	cm, err := wr.rt.CompileModule(ctx, bin)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errf(CodeArtifact, "artifact is not a valid WebAssembly module: %v", err)
	}
	if err := checkImports(cm); err != nil {
		_ = cm.Close(context.Background())
		return nil, nil, err
	}
	if _, ok := cm.ExportedFunctions()["_start"]; !ok {
		_ = cm.Close(context.Background())
		return nil, nil, errf(CodeArtifact, "artifact is not a WASI command module (no _start export)")
	}
	if len(wr.compiled) >= maxCompiled {
		for k, old := range wr.compiled {
			_ = old.Close(context.Background())
			delete(wr.compiled, k)
			break
		}
	}
	wr.compiled[key] = cm
	return wr.rt, cm, nil
}

// Exec runs one request through a fresh module instance.
func (r *WasmRunner) Exec(ctx context.Context, spec ExecSpec) (out []byte, info ExecInfo, err error) {
	info.Runner = r.Name()
	start := time.Now()
	defer func() { info.Duration = time.Since(start) }()
	if err := ctx.Err(); err != nil {
		info.Closed = true
		return nil, info, errf(CodeCancelled, "run cancelled before start")
	}
	lim := spec.Limits
	budget := lim.TimeoutMs
	if lim.CPUMs > 0 && lim.CPUMs < budget {
		budget = lim.CPUMs
	}
	if budget <= 0 {
		budget = DefaultLimits.TimeoutMs
	}
	memMB := lim.MemoryMB
	if memMB <= 0 {
		memMB = DefaultLimits.MemoryMB
	}
	// Compilation (once per artifact and memory limit) is host work and does not count
	// against the plugin's budget.
	rt, compiled, err := r.module(ctx, memMB, spec.Binary)
	if err != nil {
		info.Closed = true
		if _, typed := AsError(err); !typed {
			return nil, info, errf(CodeCancelled, "run cancelled while compiling")
		}
		return nil, info, err
	}
	rctx, cancel := context.WithTimeout(ctx, time.Duration(budget)*time.Millisecond)
	defer cancel()

	stdout := &capWriter{max: lim.OutputBytes}
	if stdout.max <= 0 {
		stdout.max = DefaultLimits.OutputBytes
	}
	stderr := &capWriter{max: stderrCap, truncate: true}
	clk := &virtualClock{}
	cfg := wazero.NewModuleConfig().
		WithName("").
		WithArgs("plugin").
		WithStdin(bytes.NewReader(spec.Stdin)).
		WithStdout(stdout).
		WithStderr(stderr).
		WithWalltime(clk.walltime, sys.ClockResolution(1)).
		WithNanotime(clk.nanotime, sys.ClockResolution(1)).
		WithNanosleep(clk.sleep).
		WithOsyield(func() {}).
		WithRandSource(newDeterministicRand())
	mod, runErr := rt.InstantiateModule(rctx, compiled, cfg)
	if mod != nil {
		_ = mod.Close(context.Background())
	}
	info.Closed = true
	info.StdoutBytes, info.StderrBytes = stdout.n, stderr.n
	var exit *sys.ExitError
	if errors.As(runErr, &exit) {
		info.ExitCode = int(exit.ExitCode())
	} else if runErr != nil {
		info.ExitCode = -1
	}
	switch {
	case stdout.overflow:
		return nil, info, errf(CodeQuota, "output exceeded %d bytes", stdout.max)
	case runErr == nil:
		return stdout.buf.Bytes(), info, nil
	case exit != nil && (exit.ExitCode() == sys.ExitCodeDeadlineExceeded || exit.ExitCode() == sys.ExitCodeContextCanceled), rctx.Err() != nil:
		return nil, info, r.ctxError(ctx, budget)
	case outOfMemory(stderr.buf.String(), runErr):
		return nil, info, errf(CodeQuota, "memory limit of %d MB exceeded", memMB)
	case exit != nil:
		return nil, info, errf(CodeFailed, "plugin exited with code %d", exit.ExitCode())
	}
	return nil, info, errf(CodeFailed, "plugin trapped: %s", firstLine(runErr.Error()))
}

// ctxError distinguishes a caller cancellation from the sandbox's own time budget.
func (r *WasmRunner) ctxError(parent context.Context, budgetMs int) error {
	if parent.Err() != nil {
		return errf(CodeCancelled, "run cancelled")
	}
	return errf(CodeTimeout, "run exceeded its %d ms budget", budgetMs)
}

// checkImports refuses modules importing any host function other than WASI preview1: the
// sandbox exposes no other host capability (no network, no host calls).
func checkImports(m wazero.CompiledModule) error {
	for _, f := range m.ImportedFunctions() {
		mod, name, _ := f.Import()
		if mod != wasi_snapshot_preview1.ModuleName {
			return errf(CodePolicy, "module imports %s.%s: only %s is provided to plugins", mod, name, wasi_snapshot_preview1.ModuleName)
		}
	}
	for _, mem := range m.ImportedMemories() {
		mod, name, _ := mem.Import()
		return errf(CodePolicy, "module imports memory %s.%s: plugins must define their own memory", mod, name)
	}
	return nil
}

func outOfMemory(stderr string, err error) bool {
	s := strings.ToLower(stderr)
	// "out of memory" and, when the runtime cannot even grow its own metadata (Go 1.26 under a
	// tight cap), "runtime: cannot allocate memory": both are a memory.grow refused at the cap.
	if strings.Contains(s, "out of memory") || strings.Contains(s, "cannot allocate memory") {
		return true
	}
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "memory") && strings.Contains(strings.ToLower(err.Error()), "limit")
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// capWriter keeps at most max bytes. Past the cap it either fails the write (stdout: the run
// fails with QUOTA_EXCEEDED) or drops the rest (stderr).
type capWriter struct {
	buf      bytes.Buffer
	max      int64
	n        int
	truncate bool
	overflow bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.n += len(p)
	room := w.max - int64(w.buf.Len())
	if int64(len(p)) <= room {
		return w.buf.Write(p)
	}
	if w.truncate {
		if room > 0 {
			w.buf.Write(p[:room])
		}
		return len(p), nil
	}
	w.overflow = true
	return 0, errors.New("output quota exceeded")
}

// virtualClock is the deterministic clock of one run.
type virtualClock struct {
	mu sync.Mutex
	ns int64
}

func (c *virtualClock) nanotime() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ns += clockStep
	return c.ns
}

func (c *virtualClock) walltime() (int64, int32) {
	t := sandboxEpoch + c.nanotime()
	return t / int64(time.Second), int32(t % int64(time.Second))
}

func (c *virtualClock) sleep(ns int64) {
	if ns <= 0 {
		return
	}
	c.mu.Lock()
	c.ns += ns
	c.mu.Unlock()
}

// deterministicRand is a sha256 counter stream from a fixed seed.
type deterministicRand struct {
	ctr uint64
	buf []byte
}

func newDeterministicRand() *deterministicRand { return &deterministicRand{} }

func (r *deterministicRand) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if len(r.buf) == 0 {
			var block [8 + 17]byte
			copy(block[8:], "sf-plugin-rand/v1")
			binary.BigEndian.PutUint64(block[:8], r.ctr)
			r.ctr++
			sum := sha256.Sum256(block[:])
			r.buf = sum[:]
		}
		c := copy(p[n:], r.buf)
		r.buf = r.buf[c:]
		n += c
	}
	return n, nil
}
