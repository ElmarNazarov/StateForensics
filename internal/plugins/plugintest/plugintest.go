// Package plugintest builds the synthetic sample plugin to WebAssembly and installs it in a
// plugin directory for tests. It needs the Go toolchain on PATH (the test environment).
package plugintest

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/plugins"
)

// Identity of a sample plugin build.
type Identity struct {
	Name, Version, Kind string
}

var (
	TransformID = Identity{"sample-transform", "1.0.0", plugins.KindTransform}
	LabID       = Identity{"sample-lab", "1.0.0", plugins.KindLabAdapter}
)

var (
	mu     sync.Mutex
	builds = map[Identity][]byte{}
)

// Runner is shared by the tests of one package so each artifact is compiled once.
var Runner = &plugins.WasmRunner{}

// Build compiles the sample plugin with the given identity (GOOS=wasip1 GOARCH=wasm) and
// returns the module bytes; builds are cached per process.
func Build(t testing.TB, id Identity) []byte {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if b, ok := builds[id]; ok {
		return b
	}
	_, self, _, _ := runtime.Caller(0)
	src := filepath.Join(filepath.Dir(self), "testdata", "sampleplugin")
	out := filepath.Join(t.TempDir(), "plugin.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false",
		"-ldflags", "-s -w -X main.name="+id.Name+" -X main.version="+id.Version+" -X main.kind="+id.Kind, "-o", out, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOFLAGS=")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build sample plugin: %v\n%s", err, b)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	builds[id] = b
	return b
}

// MinMemoryPages returns the minimum linear memory (64 KiB pages) that a module declares in
// its memory section, 0 when it declares none.
func MinMemoryPages(t testing.TB, module []byte) uint32 {
	t.Helper()
	if len(module) < 8 || string(module[:4]) != "\x00asm" {
		t.Fatal("not a WebAssembly module")
	}
	uleb := func(b []byte, i int) (uint32, int) {
		var v uint32
		for shift := 0; i < len(b); shift += 7 {
			c := b[i]
			i++
			v |= uint32(c&0x7f) << shift
			if c&0x80 == 0 {
				return v, i
			}
		}
		t.Fatal("truncated LEB128 in module")
		return 0, i
	}
	for i := 8; i < len(module); {
		id := module[i]
		size, next := uleb(module, i+1)
		if id == 5 { // memory section: count, then flags and minimum of the first memory
			_, j := uleb(module, next)
			_, j = uleb(module, j) // limits flags
			min, _ := uleb(module, j)
			return min
		}
		i = next + int(size)
	}
	return 0
}

// Install writes the module (and conformance fixtures, when given) to
// <dir>/<name>/<version>/ and returns a manifest pinning its digest.
func Install(t testing.TB, dir string, id Identity, module, fixtures []byte) domain.PluginManifest {
	t.Helper()
	pd := filepath.Join(dir, id.Name, id.Version)
	if err := os.MkdirAll(pd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pd, "plugin.wasm"), module, 0o644); err != nil {
		t.Fatal(err)
	}
	if fixtures != nil {
		if err := os.WriteFile(filepath.Join(pd, "conformance.json"), fixtures, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := domain.PluginManifest{Name: id.Name, Version: id.Version, Kind: id.Kind, Protocol: plugins.Protocol,
		Contract: plugins.ContractFor[id.Kind], Digest: plugins.Digest(module), License: "Apache-2.0", Entrypoint: "plugin.wasm"}
	if id.Kind == plugins.KindTransform {
		m.EntityTypes = []string{"order_line"}
	} else {
		m.Actions = []string{"set_status@1"}
	}
	return m
}

// TransformFixtures is a golden conformance case for the sample transform.
const TransformFixtures = `{"cases":[{"name":"maps-and-rejects",
 "input":{"source":"erp","entity_type":"order_line","canonical_fields":["order_no","line","qty"],
  "records":[{"index":0,"fields":{"ORDER_NO":"10482","Line":"1","qty":"10","junk":"x"}},{"index":1,"fields":{"QTY":"5"}}]},
 "expect":{"records":[{"index":0,"fields":{"order_no":"10482","line":"1","qty":"10"}}],"rejects":[{"index":1,"reason":"missing_order_no"}]}}]}`

// LabFixtures is a golden conformance case for the sample lab adapter.
const LabFixtures = `{"cases":[{"name":"sets-status",
 "input":{"adapter":"set_status@1","logical_id":"order_line:10482:1","params":{"status":"SHIPPED"},"idempotency_key":"k1",
  "entity":{"logical_id":"order_line:10482:1","status":"APPROVED"},"applied_keys":[]},
 "expect":{"applied":true,"deduplicated":false,"entity":{"logical_id":"order_line:10482:1","status":"SHIPPED"},
  "outbound":[{"channel":"notification","target":"mock://outbox","mocked":true}],"log":["status set"]}}]}`
