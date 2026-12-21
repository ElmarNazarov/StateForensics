package service_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func doctorSvc(t *testing.T) (*service.Service, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	imports := filepath.Join(dir, "imports")
	if err := os.MkdirAll(imports, 0o750); err != nil {
		t.Fatal(err)
	}
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: imports}), dir
}

func checksByName(cs []service.DoctorCheck) map[string]service.DoctorCheck {
	out := map[string]service.DoctorCheck{}
	for _, c := range cs {
		out[c.Name] = c
	}
	return out
}

func casObjects(t *testing.T, root string) int {
	t.Helper()
	n := 0
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// SF-NFR-22 / §17.4: doctor checks versions, memory and disk, runtime, store, CAS, lab
// reachability, capabilities and permissions, each with a level and a detail.
func TestDoctorReportsEverySection(t *testing.T) {
	svc, dir := doctorSvc(t)
	runner, stop, err := lab.StartInProcess()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	svc.Lab = runner
	byName := checksByName(svc.Doctor(context.Background()))
	for _, n := range []string{"version", "api-contract", "go-runtime", "engine", "metadata-store", "schema-migrations", "clock-skew", "cas", "lab",
		"memory", "disk", "permissions", "import-root", "source-secrets", "capabilities", "live-execution", "telemetry"} {
		c, ok := byName[n]
		if !ok {
			t.Errorf("doctor has no %q check", n)
			continue
		}
		if c.Level != "ok" && c.Level != "warn" && c.Level != "fail" || c.OK != (c.Level != "fail") || c.Detail == "" {
			t.Errorf("%s: inconsistent check %+v", n, c)
		}
	}
	for _, n := range []string{"version", "api-contract", "cas", "lab", "memory", "disk", "permissions", "capabilities", "live-execution", "metadata-store"} {
		if byName[n].Level == "fail" {
			t.Errorf("%s failed on a healthy install: %s", n, byName[n].Detail)
		}
	}
	if d := byName["version"].Detail; !strings.Contains(d, service.Version) {
		t.Errorf("version detail %q", d)
	}
	if d := byName["api-contract"].Detail; !strings.Contains(d, service.APIContractVersion) {
		t.Errorf("api-contract detail %q", d)
	}
	if d := byName["lab"].Detail; !strings.Contains(d, "compose-demo@1") || !strings.Contains(d, "isolated") {
		t.Errorf("lab detail %q: the lab must be contacted, not assumed", d)
	}
	if d := byName["disk"].Detail; !strings.Contains(d, "free") {
		t.Errorf("disk detail %q", d)
	}
	if d := byName["memory"].Detail; !strings.Contains(d, "MiB") {
		t.Errorf("memory detail %q", d)
	}
	if n := casObjects(t, filepath.Join(dir, "cas")); n != 0 {
		t.Errorf("doctor left %d object(s) in the CAS", n)
	}
	b, _ := json.Marshal(byName["cas"])
	if !strings.Contains(string(b), `"level":"ok"`) {
		t.Errorf("cas check json %s", b)
	}
}

// §17.4: the lab check contacts the lab; an unreachable or non-isolated endpoint fails.
func TestDoctorLabCheckContactsTheLab(t *testing.T) {
	svc, _ := doctorSvc(t)
	svc.Lab = &lab.Runner{Profiles_: map[string]string{"compose-demo@1": "http://127.0.0.1:1"}, HTTP: &http.Client{Timeout: 2 * time.Second}}
	if c := checksByName(svc.Doctor(context.Background()))["lab"]; c.Level != "fail" || !strings.Contains(c.Detail, "compose-demo@1") {
		t.Fatalf("unreachable lab: %+v", c)
	}
	shared := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"profile":"compose-demo@1","network":"shared"}`))
	}))
	defer shared.Close()
	svc.Lab = &lab.Runner{Profiles_: map[string]string{"compose-demo@1": shared.URL}, HTTP: &http.Client{}}
	if c := checksByName(svc.Doctor(context.Background()))["lab"]; c.Level != "fail" || !strings.Contains(c.Detail, "isolated") {
		t.Fatalf("non-isolated lab: %+v", c)
	}
	svc.Lab = nil
	if c := checksByName(svc.Doctor(context.Background()))["lab"]; c.Level != "warn" {
		t.Fatalf("no lab configured should warn: %+v", c)
	}
}

// §17.4: doctor's CAS probe leaves nothing behind and removes the unreferenced probe
// object earlier versions wrote on every run.
func TestDoctorCASProbeLeavesNoJunk(t *testing.T) {
	svc, dir := doctorSvc(t)
	if _, err := svc.CAS.Put(context.Background(), "sanitized", []byte("doctor")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if c := checksByName(svc.Doctor(context.Background()))["cas"]; c.Level != "ok" {
			t.Fatalf("cas: %+v", c)
		}
	}
	if n := casObjects(t, filepath.Join(dir, "cas")); n != 0 {
		t.Fatalf("%d CAS object(s) left after doctor runs", n)
	}
}

type infoStore struct {
	storage.Store
	info storage.Info
}

func (s infoStore) Info(context.Context) (storage.Info, error) { return s.info, nil }

// §13/§17.4: clock skew against the database and the schema migration level are checked.
func TestDoctorClockSkewAndSchemaLevel(t *testing.T) {
	svc, _ := doctorSvc(t)
	base := svc.Store
	svc.Store = infoStore{Store: base, info: storage.Info{Backend: "postgres", ServerVersion: "17.2", SchemaVersion: storage.ExpectedSchemaVersion(), Now: time.Now().Add(30 * time.Second)}}
	byName := checksByName(svc.Doctor(context.Background()))
	if c := byName["clock-skew"]; c.Level != "fail" {
		t.Fatalf("30s skew: %+v", c)
	}
	if c := byName["schema-migrations"]; c.Level != "ok" {
		t.Fatalf("current schema: %+v", c)
	}
	if c := byName["metadata-store"]; !strings.Contains(c.Detail, "17.2") {
		t.Fatalf("store version missing: %+v", c)
	}
	svc.Store = infoStore{Store: base, info: storage.Info{Backend: "postgres", ServerVersion: "17.2", SchemaVersion: storage.ExpectedSchemaVersion() - 1, Now: time.Now()}}
	byName = checksByName(svc.Doctor(context.Background()))
	if c := byName["clock-skew"]; c.Level != "ok" {
		t.Fatalf("no skew: %+v", c)
	}
	if c := byName["schema-migrations"]; c.Level != "fail" {
		t.Fatalf("pending migration: %+v", c)
	}
	svc.Store = base
	if c := checksByName(svc.Doctor(context.Background()))["clock-skew"]; c.Level == "fail" {
		t.Fatalf("file store has no server clock: %+v", c)
	}
}

// §17.4: minimum free disk and memory are enforced (configurable minimums).
func TestDoctorEnforcesDiskAndMemoryMinimums(t *testing.T) {
	svc, _ := doctorSvc(t)
	t.Setenv("SF_DOCTOR_MIN_FREE_DISK_MB", "999999999")
	t.Setenv("SF_DOCTOR_MIN_MEMORY_MB", "999999999")
	byName := checksByName(svc.Doctor(context.Background()))
	if c := byName["disk"]; c.Level != "fail" {
		t.Fatalf("disk minimum not enforced: %+v", c)
	}
	if c := byName["memory"]; c.Level != "fail" && !strings.Contains(c.Detail, "not measured") {
		t.Fatalf("memory minimum not enforced: %+v", c)
	}
}

// §17.3/§17.4: the data directory, secrets, signing keys and token files must not be
// readable by other users.
func TestDoctorFlagsLoosePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	svc, dir := doctorSvc(t)
	if c := checksByName(svc.Doctor(context.Background()))["permissions"]; c.Level != "ok" {
		t.Fatalf("tight permissions: %+v", c)
	}
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		mode os.FileMode
	}{{dir, 0o777}, {filepath.Join(dir, "secrets"), 0o755}, {filepath.Join(dir, "bootstrap-admin.token"), 0o644}} {
		if strings.HasSuffix(tc.path, ".token") {
			if err := os.WriteFile(tc.path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chmod(tc.path, tc.mode); err != nil {
			t.Fatal(err)
		}
		c := checksByName(svc.Doctor(context.Background()))["permissions"]
		if c.Level != "fail" || !strings.Contains(c.Detail, filepath.Base(tc.path)) {
			t.Fatalf("%s %o: %+v", tc.path, tc.mode, c)
		}
		restore := os.FileMode(0o700)
		if strings.HasSuffix(tc.path, ".token") {
			restore = 0o600
		}
		if err := os.Chmod(tc.path, restore); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if c := checksByName(svc.Doctor(context.Background()))["permissions"]; c.Level != "warn" {
		t.Fatalf("group-accessible data dir (fsGroup volumes) should warn: %+v", c)
	}
}
