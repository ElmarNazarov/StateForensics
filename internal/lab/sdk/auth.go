package sdk

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
)

// Authentication of runner → lab calls, shared by every lab profile server (the fixture
// service and the plugin-lab@1 profile): every call except the profile handshake carries
// X-SF-Lab-Project, X-SF-Lab-Trial and Authorization: Bearer hex(HMAC-SHA256(secret,
// "sf-lab/v1\n"+project+"\n"+trial)). A run id must start with "<trial>-", and a run is
// visible only to the project that created it.
const (
	HeaderProject = "X-SF-Lab-Project"
	HeaderTrial   = "X-SF-Lab-Trial"
	AuthScheme    = "hmac-sha256/sf-lab/v1"
)

// Sign returns the per-trial bearer token.
func Sign(secret []byte, project, trial string) string {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte("sf-lab/v1\n" + project + "\n" + trial))
	return hex.EncodeToString(m.Sum(nil))
}

// Authenticate checks the per-trial signature of r for run and returns the calling project.
// An empty secret refuses every call.
func Authenticate(secret []byte, r *http.Request, run string) (string, bool) {
	project, trial := r.Header.Get(HeaderProject), r.Header.Get(HeaderTrial)
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if len(secret) == 0 || project == "" || trial == "" || tok == "" || !strings.HasPrefix(run, trial+"-") {
		return "", false
	}
	return project, hmac.Equal([]byte(tok), []byte(Sign(secret, project, trial)))
}
