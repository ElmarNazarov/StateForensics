package service_test

import (
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

// credentials must not be carried in a location query string.
func TestValidateSpecRejectsCredentialQuery(t *testing.T) {
	base := erpSpec()
	for _, loc := range []string{"https://api.example.test/x?api_key=S3CRET", "https://h.test/o?access_token=t", "https://h.test/o?$top=5&X-Amz-Signature=abc", "https://h.test/o?password=p", "https://h.test/o?sig=abc"} {
		s := base
		s.Location = loc
		if _, bad := service.ValidateSpec(s)["location"]; !bad {
			t.Errorf("location %q with credentials accepted", loc)
		}
	}
	for _, loc := range []string{"https://h.test/odata/Orders?$top=5&$filter=Status", "erp_order_lines.csv", "https://h.test/o?keyword=a"} {
		s := base
		s.Location = loc
		if msg, bad := service.ValidateSpec(s)["location"]; bad {
			t.Errorf("location %q rejected: %s", loc, msg)
		}
	}
}

// before source-owner approval, validation must not read records.
func TestValidateBeforeApprovalReadsNoData(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "erp_order_lines.csv", s1ERP+"10484,1,7,DRAFT,2026-12-19T10:00:00Z\n")
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "validate"}))
	src := m(svc.CreateSource(alice, prj.ID, erpSpec()))
	d := m(svc.ValidateSource(alice, prj.ID, src.ID))
	if len(d.Fields) != 0 || d.Sample != 0 {
		t.Fatalf("pre-approval validation read data: %+v", d)
	}
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	d = m(svc.ValidateSource(alice, prj.ID, src.ID))
	if len(d.Fields) == 0 || d.Sample != 3 {
		t.Fatalf("approved validation must discover fields: %+v", d)
	}
}
