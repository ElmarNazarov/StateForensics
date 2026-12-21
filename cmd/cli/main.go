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
	"os"
	"os/signal"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	root := newRoot()
	// Each command is one trace: the root span's traceparent travels with every API call
	// (remote or in-process), into the jobs it submits, the engine and the lab (SF-FR-34).
	// Spans are exported only with SF_OTEL_EXPORTER=otlp.
	shutdown, terr := telemetry.Setup(ctx, telemetry.ConfigFromEnv("stateforensics-cli", service.Version))
	if terr != nil {
		fmt.Fprintln(os.Stderr, "error:", terr)
		os.Exit(2)
	}
	ctx, span := telemetry.Start(ctx, "cli")
	err := root.ExecuteContext(ctx)
	span.End()
	_ = shutdown(context.WithoutCancel(ctx))
	if ctx.Err() != nil {
		fmt.Fprintln(os.Stderr, "interrupted")
		os.Exit(130)
	}
	var ex *exitError
	if errors.As(err, &ex) {
		if ex.msg != "" {
			fmt.Fprintln(os.Stderr, ex.msg)
		}
		os.Exit(ex.code)
	}
	if err != nil {
		e := service.AsError(err)
		fmt.Fprintf(os.Stderr, "error: %s: %s\n", e.Code, e.Message)
		for k, v := range e.Fields {
			fmt.Fprintf(os.Stderr, "  %s: %s\n", k, v)
		}
		printCorrelation(os.Stderr, e)
		os.Exit(service.ExitCode(err))
	}
}

type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }
