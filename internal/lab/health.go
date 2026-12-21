package lab

import (
	"context"
	"fmt"
	"net/http"
	"sort"

	"github.com/stateforensics/stateforensics/internal/service"
)

// CheckHealth contacts every profile endpoint with the same isolation handshake a rehearsal
// performs (GET /v1/lab/profile must answer with the profile name and network "isolated").
// It sends no action and changes no lab state; doctor uses it (§17.4).
func (r *Runner) CheckHealth(ctx context.Context) []service.LabHealth {
	names := r.Profiles()
	sort.Strings(names)
	out := make([]service.LabHealth, 0, len(names))
	for _, p := range names {
		base := r.Profiles_[p]
		if !r.isolatedHost(base) {
			out = append(out, service.LabHealth{Profile: p, Detail: "endpoint is neither loopback nor an allowlisted lab host (SF_LAB_ALLOW_HOSTS)"})
			continue
		}
		var prof struct {
			Profile  string            `json:"profile"`
			Network  string            `json:"network"`
			Adapters map[string]string `json:"adapters"`
		}
		code, err := r.call(ctx, http.MethodGet, base, "/v1/lab/profile", nil, &prof)
		switch {
		case err != nil:
			out = append(out, service.LabHealth{Profile: p, Detail: "unreachable: " + err.Error()})
		case code != http.StatusOK:
			out = append(out, service.LabHealth{Profile: p, Detail: fmt.Sprintf("handshake returned HTTP %d", code)})
		case prof.Profile != p || prof.Network != "isolated":
			out = append(out, service.LabHealth{Profile: p, Detail: fmt.Sprintf("did not confirm an isolated lab profile (profile %q, network %q)", prof.Profile, prof.Network)})
		default:
			out = append(out, service.LabHealth{Profile: p, OK: true, Detail: fmt.Sprintf("reachable, isolated network, %d adapter(s)", len(prof.Adapters))})
		}
	}
	return out
}
