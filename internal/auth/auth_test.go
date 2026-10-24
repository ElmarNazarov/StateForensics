package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SF-T-01: guessed project IDs denied, roles enforced, revocation effective.
func TestAuthorizationMatrix(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	az := Authorizer{Store: st}
	_ = AddMember(ctx, st, "p1", "ana", domain.RoleDeveloper)
	_ = AddMember(ctx, st, "p1", "ops", domain.RoleOperator)
	_ = AddMember(ctx, st, "p1", "rev", domain.RoleReviewer)
	ana := &Principal{Subject: "ana", Kind: "user"}
	if err := az.Authorize(ctx, ana, "p2", ProjectRead); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-member must get not found, got %v", err)
	}
	if err := az.Authorize(ctx, ana, "p1", EvidenceRead); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, ana, "p1", RulesApprove); !errors.Is(err, ErrForbidden) {
		t.Fatal("developer cannot approve rules")
	}
	if err := az.Authorize(ctx, &Principal{Subject: "ops"}, "p1", EvidenceRead); !errors.Is(err, ErrForbidden) {
		t.Fatal("operator is not an automatic evidence reader")
	}
	if err := az.Authorize(ctx, &Principal{Subject: "rev"}, "p1", PlanApprove); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, nil, "p1", ProjectRead); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("nil principal")
	}
}

func TestServiceTokenScopesAndRevocation(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	az := Authorizer{Store: st}
	_ = AddMember(ctx, st, "p1", "svc:mcp", domain.RoleService)
	tok, rec, err := IssueToken(ctx, st, "svc:mcp", []string{"read"}, []string{"p1"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Authenticate(ctx, st, tok)
	if err != nil || p.Kind != "service" {
		t.Fatalf("auth: %v %+v", err, p)
	}
	if err := az.Authorize(ctx, p, "p1", EvidenceRead); err != nil {
		t.Fatal(err)
	}
	if err := az.Authorize(ctx, p, "p1", LabRehearse); !errors.Is(err, ErrForbidden) {
		t.Fatal("read-only token cannot rehearse")
	}
	if err := az.Authorize(ctx, p, "p2", ProjectRead); !errors.Is(err, ErrNotFound) {
		t.Fatal("token restricted to p1")
	}
	_ = RevokeToken(ctx, st, rec.ID)
	if _, err := Authenticate(ctx, st, tok); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("revoked token must fail")
	}
	if _, err := Authenticate(ctx, st, "sf_guess"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatal("guessed token")
	}
}
