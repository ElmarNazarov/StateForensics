package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// KPolicy is the object kind of project policies: the current policy is stored under
// PolicyCurrentID and every version under PolicyVersionID(n).
const KPolicy = "project_policy"

// PolicyCurrentID names the policy in force.
const PolicyCurrentID = "current"

// PolicyVersionID names the stored copy of one policy version.
func PolicyVersionID(v int) string { return fmt.Sprintf("v%06d", v) }

// roleExtras are the actions an owner may add to a role beyond its defaults: a role's bounds
// are its defaults plus these. Approval actions are never added to a role that lacks them
// (separation of duties), and ProjectPolicy belongs to owners only.
var roleExtras = map[domain.Role][]Action{
	// An operator is not an automatic evidence reader (§3, §17.3); an owner may decide so.
	domain.RoleOperator:  {EvidenceRead, AuditRead},
	domain.RoleAuditor:   {BundleExport},
	domain.RoleDeveloper: {MatchReview},
}

// RoleBounds returns the actions a policy may give a role (its defaults plus its extras).
func RoleBounds(r domain.Role) []Action {
	out := slices.Clone(roleMatrix[r])
	for _, a := range roleExtras[r] {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// DefaultPolicy is the implicit version-0 policy of a project that never stored one: the
// default role matrix, exports allowed, and self-approval left to the deployment (it is
// effective only where the deployment permits it).
func DefaultPolicy(project string) domain.ProjectPolicy {
	p := domain.ProjectPolicy{ProjectID: project, AllowSelfApproval: true, ExportAllowed: true}
	p.Hash = PolicyHash(p)
	return p
}

// normalizedOverrides sorts and de-duplicates each role's actions (canonical form).
func normalizedOverrides(in map[domain.Role][]string) map[domain.Role][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[domain.Role][]string, len(in))
	for r, as := range in {
		c := slices.Clone(as)
		sort.Strings(c)
		out[r] = slices.Compact(c)
		if out[r] == nil {
			out[r] = []string{}
		}
	}
	return out
}

// PolicyHash is the sha256 of the policy's canonical content (version and metadata excluded).
func PolicyHash(p domain.ProjectPolicy) string {
	b, _ := json.Marshal(struct {
		AllowSelfApproval bool                     `json:"allow_self_approval"`
		ExportAllowed     bool                     `json:"export_allowed"`
		RoleOverrides     map[domain.Role][]string `json:"role_overrides"`
	}{p.AllowSelfApproval, p.ExportAllowed, normalizedOverrides(p.RoleOverrides)})
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// ErrPolicyBounds wraps every reason a policy is rejected.
var ErrPolicyBounds = errors.New("policy out of bounds")

// NormalizePolicy validates role overrides against the role bounds and returns the policy
// with canonical overrides and a fresh hash.
func NormalizePolicy(p domain.ProjectPolicy) (domain.ProjectPolicy, error) {
	for r, as := range p.RoleOverrides {
		if !domain.ValidRole(r) {
			return p, fmt.Errorf("%w: unknown role %q", ErrPolicyBounds, r)
		}
		if r == domain.RoleOwner {
			return p, fmt.Errorf("%w: the owner role cannot be overridden", ErrPolicyBounds)
		}
		bounds := RoleBounds(r)
		for _, a := range as {
			if !slices.Contains(AllActions, Action(a)) {
				return p, fmt.Errorf("%w: unknown action %q", ErrPolicyBounds, a)
			}
			if !slices.Contains(bounds, Action(a)) {
				return p, fmt.Errorf("%w: role %s cannot be given %s", ErrPolicyBounds, r, a)
			}
		}
	}
	p.RoleOverrides = normalizedOverrides(p.RoleOverrides)
	p.Hash = PolicyHash(p)
	return p, nil
}

// PolicyAllows reports whether role may perform a under policy p. Owners always hold every
// action; other roles use their override when the policy has one, else the defaults.
func PolicyAllows(p domain.ProjectPolicy, r domain.Role, a Action) bool {
	if r == domain.RoleOwner {
		return RoleAllows(r, a)
	}
	if a == ProjectPolicy {
		return false
	}
	if ov, ok := p.RoleOverrides[r]; ok {
		return slices.Contains(ov, string(a)) && slices.Contains(RoleBounds(r), a)
	}
	return RoleAllows(r, a)
}

// EffectivePolicy returns the project's current policy, or the default when none is stored.
func EffectivePolicy(ctx context.Context, st storage.Store, project string) (domain.ProjectPolicy, error) {
	var p domain.ProjectPolicy
	err := st.Get(ctx, KPolicy, project, PolicyCurrentID, &p)
	if errors.Is(err, storage.ErrNotFound) {
		return DefaultPolicy(project), nil
	}
	return p, err
}
