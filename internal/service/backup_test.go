package service_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/service"
)

func admin() context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: "root", Kind: "user", Admin: true})
}

// TestRestoreRejectsMalformedBackupAsInvalidInput: a wrong file is a client error (400,
// CLI exit 2), not an internal error.
func TestRestoreRejectsMalformedBackupAsInvalidInput(t *testing.T) {
	svc := newSvc(t)
	for _, in := range []string{"not json", `{"version":9}`} {
		if err := svc.Restore(admin(), strings.NewReader(in)); code(err) != service.CodeInvalidInput {
			t.Fatalf("%q: want %s, got %v", in, service.CodeInvalidInput, err)
		}
	}
}

// TestRestoreIsAuditedAndArchivesReplacedChain: restore replaces the audit trail, so the
// replaced chain is archived in CAS and an ops.restore event recording the backup digest,
// the replaced head and the archive is chained after the restored head.
func TestRestoreIsAuditedAndArchivesReplacedChain(t *testing.T) {
	svc := newSvc(t)
	alice := as("alice")
	m(svc.CreateProject(alice, service.CreateProject{Name: "before"}))
	var backup bytes.Buffer
	if err := svc.Backup(admin(), &backup); err != nil {
		t.Fatal(err)
	}
	m(svc.CreateProject(alice, service.CreateProject{Name: "after backup"}))
	ctx := context.Background()
	head, _ := svc.Store.ListAudit(ctx, "*", 0, 1000)
	replaced := head[len(head)-1]

	if err := svc.Restore(admin(), &backup); err != nil {
		t.Fatal(err)
	}
	trail, _ := svc.Store.ListAudit(ctx, "*", 0, 1000)
	last := trail[len(trail)-1]
	if last.Action != "ops.restore" || last.Actor != "root" {
		t.Fatalf("restore must be audited, last event: %+v", last)
	}
	if len(trail) > 1 && last.PrevHash != trail[len(trail)-2].Hash {
		t.Fatal("ops.restore must be chained after the restored head")
	}
	var detail struct {
		BackupDigest string `json:"backup_digest"`
		ReplacedSeq  int64  `json:"replaced_head_seq"`
		ReplacedHash string `json:"replaced_head_hash"`
		Archive      string `json:"replaced_audit_archive"`
	}
	if err := json.Unmarshal(last.Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(detail.BackupDigest, "sha256:") || detail.ReplacedSeq != replaced.Seq || detail.ReplacedHash != replaced.Hash {
		t.Fatalf("ops.restore detail: %+v (replaced head %d %s)", detail, replaced.Seq, replaced.Hash)
	}
	arch, err := svc.CAS.Get(ctx, "restricted", detail.Archive)
	if err != nil {
		t.Fatalf("replaced audit chain not archived: %v", err)
	}
	if !bytes.Contains(arch, []byte(replaced.Hash)) {
		t.Fatal("archive must hold the replaced audit events")
	}
	// A non-admin cannot restore.
	if err := svc.Restore(alice, strings.NewReader(`{"version":1}`)); code(err) != service.CodePolicyDenied {
		t.Fatalf("non-admin restore: %v", err)
	}
}
