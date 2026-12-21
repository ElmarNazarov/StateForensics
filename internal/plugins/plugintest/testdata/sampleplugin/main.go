// Command sampleplugin is a synthetic sf-plugin/1 plugin used by the test suites. Its identity
// (name, version, kind) is set at link time. Besides the contract operations it implements
// a few test-only operations (op "sf-test-*") that misbehave on purpose, so the tests can
// prove the sandbox contains them.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

var (
	name    = "sample-transform"
	version = "1.0.0"
	kind    = "transform"
)

type request struct {
	Protocol  string          `json:"protocol"`
	Contract  string          `json:"contract"`
	Op        string          `json:"op"`
	RequestID string          `json:"request_id"`
	Attempt   int             `json:"attempt"`
	Input     json.RawMessage `json:"input"`
}

type rerr struct {
	Code string `json:"code"`
}

type response struct {
	Protocol  string `json:"protocol"`
	Contract  string `json:"contract"`
	RequestID string `json:"request_id"`
	Output    any    `json:"output,omitempty"`
	Error     *rerr  `json:"error,omitempty"`
}

func contract() string {
	if kind == "lab-adapter" {
		return "sf.lab-action/v1"
	}
	return "sf.transform/v1"
}

func main() {
	raw, _ := io.ReadAll(os.Stdin)
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		os.Exit(3)
	}
	resp := response{Protocol: "sf-plugin/1", Contract: contract(), RequestID: req.RequestID}
	fail := func(code string) { resp.Error = &rerr{Code: code} }
	switch {
	case strings.HasPrefix(req.Op, "sf-test-"):
		resp.Output = hostile(req.Op)
	case req.Op == "describe":
		d := map[string]any{"name": name, "version": version, "protocol": "sf-plugin/1", "contracts": []string{contract()}}
		if kind == "lab-adapter" {
			d["actions"] = []string{"set_status@1"}
		} else {
			d["entity_types"] = []string{"order_line"}
		}
		resp.Output = d
	case req.Contract != contract():
		fail("CONTRACT_MISMATCH")
	case kind == "transform" && req.Op == "transform":
		out, code := transform(req.Input)
		if code != "" {
			fail(code)
		} else {
			resp.Output = out
		}
	case kind == "lab-adapter" && req.Op == "apply":
		out, code := apply(req.Input)
		if code != "" {
			fail(code)
		} else {
			resp.Output = out
		}
	default:
		fail("UNSUPPORTED")
	}
	b, _ := json.Marshal(resp)
	os.Stdout.Write(b)
}

type record struct {
	Index  int                `json:"index"`
	Fields map[string]*string `json:"fields"`
}

type reject struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// transform lower-cases field names, keeps the canonical ones and rejects records without an
// order number.
func transform(raw json.RawMessage) (any, string) {
	var in struct {
		EntityType      string   `json:"entity_type"`
		CanonicalFields []string `json:"canonical_fields"`
		Records         []record `json:"records"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil, "INVALID_INPUT"
	}
	if in.EntityType != "order_line" {
		return nil, "POLICY_DENIED"
	}
	allowed := map[string]bool{}
	for _, f := range in.CanonicalFields {
		allowed[f] = true
	}
	recs, rejects := []record{}, []reject{}
	for _, r := range in.Records {
		out := map[string]*string{}
		for k, v := range r.Fields {
			c := strings.ToLower(strings.TrimSpace(k))
			if allowed[c] {
				out[c] = v
			}
		}
		if v := out["order_no"]; v == nil || *v == "" {
			rejects = append(rejects, reject{Index: r.Index, Reason: "missing_order_no"})
			continue
		}
		recs = append(recs, record{Index: r.Index, Fields: out})
	}
	return map[string]any{"records": recs, "rejects": rejects}, ""
}

// apply implements set_status@1: sets the entity's status and reports a mocked notification.
func apply(raw json.RawMessage) (any, string) {
	var in struct {
		Adapter        string                     `json:"adapter"`
		LogicalID      string                     `json:"logical_id"`
		Params         map[string]string          `json:"params"`
		IdempotencyKey string                     `json:"idempotency_key"`
		Entity         map[string]json.RawMessage `json:"entity"`
		AppliedKeys    []string                   `json:"applied_keys"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Entity == nil {
		return nil, "INVALID_INPUT"
	}
	if in.Adapter != "set_status@1" {
		return nil, "POLICY_DENIED"
	}
	for _, k := range in.AppliedKeys {
		if k != "" && k == in.IdempotencyKey {
			return map[string]any{"applied": false, "deduplicated": true, "entity": in.Entity, "outbound": []any{}, "log": []string{"duplicate key ignored"}}, ""
		}
	}
	st, _ := json.Marshal(in.Params["status"])
	in.Entity["status"] = st
	return map[string]any{"applied": true, "deduplicated": false, "entity": in.Entity,
		"outbound": []map[string]any{{"channel": "notification", "target": "mock://outbox", "mocked": true}}, "log": []string{"status set"}}, ""
}

var sink [][]byte

// hostile implements the test-only misbehaviours.
func hostile(op string) any {
	switch op {
	case "sf-test-spin":
		for {
		}
	case "sf-test-hog":
		for {
			b := make([]byte, 8<<20)
			b[len(b)-1] = 1
			sink = append(sink, b)
		}
	case "sf-test-flood":
		chunk := []byte(strings.Repeat("x", 64<<10))
		for {
			if _, err := os.Stdout.Write(chunk); err != nil {
				os.Exit(4)
			}
		}
	case "sf-test-crash":
		panic("synthetic crash")
	case "sf-test-probe":
		out := map[string]any{}
		_, err := os.ReadFile("/etc/hostname")
		out["read_file"] = err != nil
		err = os.WriteFile("/tmp/sf-probe", []byte("x"), 0o600)
		out["write_file"] = err != nil
		_, err = os.ReadDir("/")
		out["read_dir"] = err != nil
		c, err := net.DialTimeout("tcp", "93.184.216.34:80", time.Second)
		if c != nil {
			c.Close()
		}
		out["dial"] = err != nil
		out["environ"] = os.Environ()
		out["args"] = os.Args
		out["now"] = time.Now().UTC().Format(time.RFC3339Nano)
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		out["random"] = hex.EncodeToString(b)
		t0 := time.Now()
		time.Sleep(10 * time.Second)
		out["slept_ms"] = time.Since(t0).Milliseconds()
		return out
	}
	return nil
}
