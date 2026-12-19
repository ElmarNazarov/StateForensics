package service_test

import (
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// SF-FR-02/SF-FR-04: a spec whose keys declare several entity types must say which type each
// record has: scope.entityType, or scope.entityTypeMap over its tables/topics/entity sets.
func TestValidateSpecRequiresDeterministicEntityType(t *testing.T) {
	base := func() domain.SourceSpec {
		s := sqlSpec("prj")
		s.Keys = map[string][]string{"order_line": {"order_no", "line"}, "order": {"order_no"}}
		s.Scope = domain.SourceScope{Tables: []string{"order_lines", "orders"}}
		return s
	}
	s := base()
	if msg := service.ValidateSpec(s)["scope.entityType"]; !strings.Contains(msg, "several entity types") {
		t.Fatalf("multi-type spec without entity type accepted: %v", service.ValidateSpec(s))
	}
	s.Scope.EntityType = "shipment"
	if _, bad := service.ValidateSpec(s)["scope.entityType"]; !bad {
		t.Fatal("scope.entityType that is not a key of keys accepted")
	}
	s = base()
	s.Scope.EntityTypeMap = map[string]string{"order_lines": "order_line"}
	if msg := service.ValidateSpec(s)["scope.entityTypeMap"]; !strings.Contains(msg, "orders") {
		t.Fatalf("table without an entity type accepted: %v", service.ValidateSpec(s))
	}
	s.Scope.EntityTypeMap["orders"] = "order"
	if errs := service.ValidateSpec(s); len(errs) != 0 {
		t.Fatalf("complete table mapping rejected: %v", errs)
	}
	s.Scope.EntityTypeMap["invoices"] = "order"
	if msg := service.ValidateSpec(s)["scope.entityTypeMap"]; !strings.Contains(msg, "invoices") {
		t.Fatalf("mapping of a table outside the scope accepted: %v", service.ValidateSpec(s))
	}
	s = base()
	s.Scope.EntityTypeMap = map[string]string{"order_lines": "order_line", "orders": "shipment"}
	if _, bad := service.ValidateSpec(s)["scope.entityTypeMap"]; !bad {
		t.Fatal("mapping to an undeclared entity type accepted")
	}
	// A CSV file has no tables to route by: several types need scope.entityType.
	c := erpSpec()
	c.Scope.EntityType = ""
	c.Keys["order"] = []string{"order_no"}
	if _, bad := service.ValidateSpec(c)["scope.entityType"]; !bad {
		t.Fatal("csv spec with several key types and no entity type accepted")
	}
	c.Scope.EntityTypeMap = map[string]string{"erp_order_lines.csv": "order_line"}
	if _, bad := service.ValidateSpec(c)["scope.entityTypeMap"]; !bad {
		t.Fatal("entityTypeMap on an adapter without tables/topics/entity sets accepted")
	}
	// One key type needs no declaration.
	one := erpSpec()
	one.Scope.EntityType = ""
	if errs := service.ValidateSpec(one); len(errs) != 0 {
		t.Fatalf("single-type spec rejected: %v", errs)
	}
}
