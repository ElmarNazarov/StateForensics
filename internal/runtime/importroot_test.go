package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The import root must never be, or contain, the data directory (bootstrap token, signing
// key, secrets, CAS, metadata), and must not sit inside one of its reserved subdirectories
//.
func TestCheckImportRootRefusesDataDirOverlap(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "data")
	cases := []struct {
		name, root string
		local      bool
		ok         bool
	}{
		{"equal", data, false, false},
		{"equal-local", data, true, false},
		{"parent-server", base, false, false},
		{"parent-local", base, true, true}, // personal CLI: reserved paths are still blocked per read
		{"reserved-secrets", filepath.Join(data, "secrets"), false, false},
		{"reserved-keys-sub", filepath.Join(data, "keys", "x"), true, false},
		{"reserved-meta", filepath.Join(data, "meta"), false, false},
		{"reserved-cas", filepath.Join(data, "cas"), false, false},
		{"dedicated-imports", filepath.Join(data, "imports"), false, true},
		{"sibling", filepath.Join(base, "imports"), false, true},
	}
	for _, c := range cases {
		err := CheckImportRoot(c.root, data, c.local)
		if (err == nil) != c.ok {
			t.Errorf("%s: CheckImportRoot(%q) err=%v, want ok=%v", c.name, c.root, err, c.ok)
		}
	}
}

func TestOpenDefaultsImportRootToDedicatedDir(t *testing.T) {
	t.Setenv("SF_IMPORT_ROOT", "")
	t.Setenv("SF_DATABASE_URL", "")
	t.Setenv("SF_S3_ENDPOINT", "")
	t.Setenv("SF_LAB_PROFILES", "")
	t.Setenv("SF_LAB_INPROCESS", "")
	t.Setenv("SF_AI_CMD", "")
	data := t.TempDir()
	rt, err := Open(context.Background(), Options{DataDir: data})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	want := filepath.Join(data, "imports")
	if rt.Svc.Cfg.ImportRoot != want {
		t.Fatalf("default import root = %q, want %q", rt.Svc.Cfg.ImportRoot, want)
	}
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Fatalf("dedicated import dir not created: %v", err)
	}
	if _, err := Open(context.Background(), Options{DataDir: data, ImportRoot: data}); err == nil {
		t.Fatal("import root equal to the data directory must be refused at startup")
	}
	t.Setenv("SF_IMPORT_ROOT", ".")
	t.Chdir(data)
	if _, err := Open(context.Background(), Options{DataDir: data}); err == nil {
		t.Fatal("SF_IMPORT_ROOT=. inside the data directory must be refused")
	}
}
