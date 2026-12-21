// Package engine calls the Rust deterministic engine (`sf-engine`) over its JSON
// stdin/stdout process boundary (ADR-0001). No credentials ever cross this boundary.
package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/stateforensics/stateforensics/internal/telemetry"
)

type Client struct {
	Bin       string
	Timeout   time.Duration
	MaxOutput int
}

type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func New() *Client {
	bin := os.Getenv("SF_ENGINE_BIN")
	if bin == "" {
		bin = "sf-engine"
	}
	return &Client{Bin: bin, Timeout: 10 * time.Minute, MaxOutput: 2 << 30}
}

// Call sends {"op": op, ...req} and decodes the "ok" payload into out.
func (c *Client) Call(ctx context.Context, op string, req any, out any) error {
	var m map[string]any
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if req == nil {
		m = map[string]any{}
	} else if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("engine request must be an object: %w", err)
	}
	m["op"] = op
	in, _ := json.Marshal(m)
	ctx, span := telemetry.Start(ctx, "engine "+op, telemetry.SpanAttributes(attribute.String("sf.engine.op", op)))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Bin)
	cmd.Stdin = bytes.NewReader(in)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// No secrets or tokens inherited; only the W3C traceparent, so the engine runs inside the
	// caller's trace (SF-FR-34).
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, telemetry.SubprocessEnv(ctx)...)
	runErr := cmd.Run()
	if runErr != nil {
		span.SetStatus(codes.Error, "engine process failed")
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Code: "RESOURCE_LIMIT", Message: "engine timeout"}
	}
	if stdout.Len() > c.MaxOutput {
		return &Error{Code: "RESOURCE_LIMIT", Message: "engine output too large"}
	}
	var resp struct {
		OK    json.RawMessage `json:"ok"`
		Error *Error          `json:"error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		if runErr != nil {
			return &Error{Code: "INTERNAL_ERROR", Message: fmt.Sprintf("engine failed: %v %s", runErr, truncate(stderr.String(), 500))}
		}
		return &Error{Code: "INTERNAL_ERROR", Message: "engine returned invalid JSON"}
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.OK, out)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Version returns the engine version (used by `doctor`).
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		Version string `json:"version"`
	}
	err := c.Call(ctx, "version", nil, &v)
	return v.Version, err
}
