// Command stateforensics is the CLI (§9). It talks to a server (--server/SF_SERVER with a
// token) or, by default, runs the same API in-process over a local data directory.
//
// Exit codes (§17.1): 0 completed as expected (not a universal safety claim); 2 policy,
// validation or block; 3 known failed condition / unsafe (e.g. confirmed mismatch under the
// gate, FAILED verdict); 4 incomplete, inconclusive or unsupported; 5 infrastructure error;
// 130 interrupted.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/spf13/cobra"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := execute(ctx, newRoot(), os.Stderr)
	stop()
	os.Exit(code)
}

// execute runs the root command and returns the process exit code (§17.1), printing errors
// to stderr.
func execute(ctx context.Context, root *cobra.Command, stderr io.Writer) int {
	// Each command is one trace: the root span's traceparent travels with every API call
	// (remote or in-process), into the jobs it submits, the engine and the lab (SF-FR-34).
	// Spans are exported only with SF_OTEL_EXPORTER=otlp.
	shutdown, terr := telemetry.Setup(ctx, telemetry.ConfigFromEnv("stateforensics-cli", service.Version))
	if terr != nil {
		fmt.Fprintln(stderr, "error:", terr)
		return 2
	}
	ctx, span := telemetry.Start(ctx, "cli")
	err := root.ExecuteContext(ctx)
	span.End()
	_ = shutdown(context.WithoutCancel(ctx))
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "interrupted")
		return 130
	}
	var ex *exitError
	if errors.As(err, &ex) {
		if ex.msg != "" {
			fmt.Fprintln(stderr, ex.msg)
		}
		return ex.code
	}
	if err != nil {
		e := service.AsError(err)
		fmt.Fprintf(stderr, "error: %s: %s\n", e.Code, e.Message)
		for k, v := range e.Fields {
			fmt.Fprintf(stderr, "  %s: %s\n", k, v)
		}
		printCorrelation(stderr, e)
		return service.ExitCode(err)
	}
	return 0
}

type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }
