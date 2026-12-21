package service_test

import (
	"testing"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SF-FR-01 / §3: the deployment's self-approval setting is only an upper bound; a project
// policy that forbids self-approval also binds source and source-revision approval.
func TestProjectPolicyForbidsSelfApprovedSources(t *testing.T) {
	dir := t.TempDir()
	st, err := storage.NewFileStore(dir + "/meta")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := service.New(st, cas.FS{Root: dir + "/cas"}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir, AllowSelfApproval: true})
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "policy"}))
	first := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	if _, err := svc.ApproveSource(alice, prj.ID, first.ID); err != nil {
		t.Fatalf("self-approval allowed by deployment and default policy: %v", err)
	}
	no, yes := false, true
	m(svc.SetPolicy(alice, prj.ID, service.PolicyUpdate{ExpectedVersion: 0, AllowSelfApproval: &no, ExportAllowed: &yes}))
	spec := wmsSpec()
	second := m(svc.CreateSource(alice, prj.ID, spec))
	if _, err := svc.ApproveSource(alice, prj.ID, second.ID); code(err) != service.CodePolicyDenied {
		t.Fatalf("self-approval of a source under a policy that forbids it: %v", err)
	}
}
