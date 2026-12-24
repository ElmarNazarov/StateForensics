package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

// cliExitNotFound is the exit code of a NOT_FOUND error (§17.1: validation class, 2).
const cliExitNotFound = 2

// cliResult is one in-process CLI invocation: what it printed to stdout and what it returned.
type cliResult struct {
	out string
	err error
}

// exit maps the result to the process exit code main() would use (§17.1).
func (r cliResult) exit() int {
	if r.err == nil {
		return 0
	}
	var ex *exitError
	if errors.As(r.err, &ex) {
		return ex.code
	}
	return service.ExitCode(r.err)
}

func (r cliResult) code() string { return service.AsError(r.err).Code }

func (r cliResult) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(r.out), &m); err != nil {
		t.Fatalf("not JSON (%v): %q", err, r.out)
	}
	return m
}

// cliExec runs the stateforensics root command in-process with args and captures stdout.
// A failed command skips cobra's post-run hook, so the local runtime is closed here as the
// process exit would.
func cliExec(t *testing.T, args ...string) cliResult {
	t.Helper()
	root := newRoot()
	root.SetArgs(args)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	runErr := root.ExecuteContext(context.Background())
	if runErr != nil && root.PersistentPostRun != nil {
		root.PersistentPostRun(root, nil)
	}
	os.Stdout = old
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return cliResult{out: out, err: runErr}
}

// cliEnv clears the environment the root command reads its flag defaults from.
func cliEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"SF_SERVER", "SF_TOKEN", "SF_PROJECT", "SF_LOG", "SF_LAB_PROFILES", "SF_DATABASE_URL"} {
		t.Setenv(k, "")
	}
}

// cliDemo returns the synthetic S1 example directory (sources, rules) as an absolute path.
func cliDemo(t *testing.T) string {
	t.Helper()
	d, err := filepath.Abs(filepath.Join("..", "..", "examples", "erp-demo"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func cliNeedEngine(t *testing.T) {
	t.Helper()
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set: the local backend needs the sf-engine binary")
	}
}

func cliWant(t *testing.T, what string, r cliResult, exit int) {
	t.Helper()
	if got := r.exit(); got != exit {
		t.Fatalf("%s: exit %d (err %v), want %d; stdout:\n%s", what, got, r.err, exit, r.out)
	}
}

func cliContains(t *testing.T, what string, r cliResult, subs ...string) {
	t.Helper()
	for _, s := range subs {
		if !strings.Contains(r.out, s) {
			t.Fatalf("%s: output lacks %q:\n%s", what, s, r.out)
		}
	}
}
