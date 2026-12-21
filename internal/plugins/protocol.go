// Package plugins runs approved StateForensics plugins: untrusted logic compiled to
// WebAssembly (WASI preview1 command modules) and executed in an in-process wazero sandbox,
// speaking a versioned JSON contract over stdin/stdout (spec §17.2, SF-FR-37). The host
// verifies the pinned sha256 digest of the artifact at registration and before every run,
// grants no capability (no filesystem, network, environment or host calls; deterministic
// clocks and randomness), enforces memory, time and output quotas, and validates every
// response against the typed contract. Nothing is downloaded: a trusted administrator
// installs plugin artifacts explicitly under the plugin directory.
//
// This package does not import the service layer; the service wires plugins into ingest
// (transform) and the lab (lab-action adapters).
package plugins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// Protocol is the host↔plugin wire protocol version.
const Protocol = "sf-plugin/1"

// Contract ids per plugin kind (typed input/output; schemas/plugin/*.schema.json).
const (
	KindTransform  = "transform"
	KindLabAdapter = "lab-adapter"

	ContractTransform = "sf.transform/v1"
	ContractLabAction = "sf.lab-action/v1"

	OpDescribe  = "describe"
	OpTransform = "transform"
	OpApply     = "apply"
)

// ContractFor maps a kind to the only contract it may declare.
var ContractFor = map[string]string{KindTransform: ContractTransform, KindLabAdapter: ContractLabAction}

// MainOp is the operation a contract's normal request uses.
var MainOp = map[string]string{ContractTransform: OpTransform, ContractLabAction: OpApply}

// Plugin error codes a plugin may return in a typed refusal.
var pluginErrorCodes = map[string]bool{"UNSUPPORTED": true, "INVALID_INPUT": true, "CONTRACT_MISMATCH": true, "POLICY_DENIED": true, "CONFLICT": true, "RETRYABLE": true}

// Request is the envelope written to the plugin's stdin (one JSON document).
type Request struct {
	Protocol   string          `json:"protocol"`
	Contract   string          `json:"contract"`
	Op         string          `json:"op"`
	RequestID  string          `json:"request_id"`
	Attempt    int             `json:"attempt"`
	DeadlineMs int             `json:"deadline_ms"`
	Input      json.RawMessage `json:"input,omitempty"`
}

// Response is the envelope the plugin writes to stdout: output or a typed error, never both.
type Response struct {
	Protocol  string          `json:"protocol"`
	Contract  string          `json:"contract"`
	RequestID string          `json:"request_id"`
	Output    json.RawMessage `json:"output,omitempty"`
	Error     *ResponseError  `json:"error,omitempty"`
}

type ResponseError struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// DescribeOutput is the answer to op "describe" (compatibility preflight).
type DescribeOutput struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Protocol    string   `json:"protocol"`
	Contracts   []string `json:"contracts"`
	EntityTypes []string `json:"entity_types,omitempty"`
	Actions     []string `json:"actions,omitempty"`
}

// ---------------------------------------------------------------- sf.transform/v1

// TransformInput carries one entity type's raw records of one page. The plugin maps each
// record's fields to canonical field names; provenance (offsets, event ids, observed time)
// stays with the host and cannot be changed by the plugin.
type TransformInput struct {
	Source          string            `json:"source"`
	EntityType      string            `json:"entity_type"`
	CanonicalFields []string          `json:"canonical_fields"`
	Records         []TransformRecord `json:"records"`
}

type TransformRecord struct {
	Index  int                `json:"index"`
	Fields map[string]*string `json:"fields"`
}

type TransformReject struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

type TransformOutput struct {
	Records []TransformRecord `json:"records"`
	Rejects []TransformReject `json:"rejects"`
}

var reasonRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

const maxFieldValue = 64 << 10

// ValidateTransformOutput checks the typed contract: every input record is answered exactly
// once (transformed or rejected with a reason code), output fields are canonical fields of
// the source, and values are bounded strings or null.
func ValidateTransformOutput(in TransformInput, out TransformOutput) error {
	want := map[int]bool{}
	for _, r := range in.Records {
		want[r.Index] = true
	}
	allowed := map[string]bool{}
	for _, f := range in.CanonicalFields {
		allowed[f] = true
	}
	seen := map[int]bool{}
	for _, r := range out.Records {
		if !want[r.Index] || seen[r.Index] {
			return fmt.Errorf("record index %d unknown or answered twice", r.Index)
		}
		seen[r.Index] = true
		for k, v := range r.Fields {
			if !allowed[k] {
				return fmt.Errorf("record %d: field %q is not a canonical field of the source", r.Index, k)
			}
			if v != nil && len(*v) > maxFieldValue {
				return fmt.Errorf("record %d: field %q value too large", r.Index, k)
			}
		}
	}
	for _, r := range out.Rejects {
		if !want[r.Index] || seen[r.Index] {
			return fmt.Errorf("reject index %d unknown or answered twice", r.Index)
		}
		if !reasonRe.MatchString(r.Reason) {
			return fmt.Errorf("reject %d: reason must match %s", r.Index, reasonRe)
		}
		seen[r.Index] = true
	}
	if len(seen) != len(want) {
		return fmt.Errorf("%d of %d records were not answered", len(want)-len(seen), len(want))
	}
	return nil
}

// ---------------------------------------------------------------- sf.lab-action/v1

// LabActionInput is one typed recovery action applied to one entity of an isolated lab run.
type LabActionInput struct {
	Adapter        string            `json:"adapter"`
	LogicalID      string            `json:"logical_id"`
	Params         map[string]string `json:"params"`
	IdempotencyKey string            `json:"idempotency_key"`
	Entity         json.RawMessage   `json:"entity"`
	// AppliedKeys are the idempotency keys already applied in this lab run.
	AppliedKeys []string `json:"applied_keys"`
}

type LabOutbound struct {
	Channel string `json:"channel"`
	Target  string `json:"target"`
	Mocked  bool   `json:"mocked"`
}

type LabActionOutput struct {
	Applied      bool            `json:"applied"`
	Deduplicated bool            `json:"deduplicated"`
	Entity       json.RawMessage `json:"entity"`
	Outbound     []LabOutbound   `json:"outbound"`
	Log          []string        `json:"log"`
}

var channelRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// ValidateLabActionOutput checks the typed contract: the entity stays the same logical entity
// (a JSON object), every outbound effect targets the mock sink (the lab never sends real
// messages), and logs are bounded.
func ValidateLabActionOutput(in LabActionInput, out LabActionOutput) error {
	var ent map[string]json.RawMessage
	if err := json.Unmarshal(out.Entity, &ent); err != nil || ent == nil {
		return fmt.Errorf("entity must be a JSON object")
	}
	var id string
	if err := json.Unmarshal(ent["logical_id"], &id); err != nil || id != in.LogicalID {
		return fmt.Errorf("entity logical_id must stay %q", in.LogicalID)
	}
	if len(out.Outbound) > 32 {
		return fmt.Errorf("too many outbound effects")
	}
	for _, o := range out.Outbound {
		if !o.Mocked || !strings.HasPrefix(o.Target, "mock://") || len(o.Target) > 200 {
			return fmt.Errorf("outbound effect to %q is not a mocked mock:// target", o.Target)
		}
		if !channelRe.MatchString(o.Channel) {
			return fmt.Errorf("outbound channel must match %s", channelRe)
		}
	}
	if len(out.Log) > 50 {
		return fmt.Errorf("too many log lines")
	}
	for _, l := range out.Log {
		if len(l) > 200 {
			return fmt.Errorf("log line too long")
		}
	}
	return nil
}

// decodeStrict decodes JSON rejecting unknown fields and trailing data.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("trailing data after JSON document")
	}
	return nil
}
