package api

// Access endpoints: browser sessions (cookie + CSRF), token listing and revocation, the
// project policy and break-glass grants (SF-FR-01, SF-FR-39, SF-NFR-15, §17.2).

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// CSRFHeader carries the session's CSRF token on state-changing cookie-authenticated requests.
const CSRFHeader = "X-SF-CSRF"

// sessionCookie is the cookie holding the browser session secret. With Secure cookies the
// __Host- prefix makes the browser refuse it unless it is Secure, host-only and Path=/.
func (s *Server) sessionCookie() string {
	if s.SecureCookies {
		return "__Host-sf_session"
	}
	return "sf_session"
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// principal authenticates a request. An Authorization header always wins: sf_ API tokens
// or OIDC ID tokens (never a session secret). Without it, the session cookie is used, and
// state-changing requests must then carry the session's CSRF token and, when the browser
// sends one, a same-origin Origin header.
func (s *Server) principal(r *http.Request) (*auth.Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || tok == "" {
			return nil, auth.ErrUnauthenticated
		}
		var p *auth.Principal
		var err error
		switch {
		case strings.HasPrefix(tok, auth.TokenPrefix):
			p, err = auth.Authenticate(r.Context(), s.Svc.Store, tok)
		case strings.HasPrefix(tok, auth.SessionPrefix):
			err = auth.ErrUnauthenticated // session secrets are accepted only from the cookie
		case s.OIDC != nil:
			p, err = s.OIDC.Verify(r.Context(), tok)
		default:
			err = auth.ErrUnauthenticated
		}
		if err != nil {
			return nil, auth.ErrUnauthenticated
		}
		// Defense in depth for §17.2: browsers mark their requests with Sec-Fetch-Site; a
		// global administrator token is never accepted from one (use the CLI or an API client).
		if p.Admin && r.Header.Get("Sec-Fetch-Site") != "" {
			return nil, service.Denied("global administrator tokens are not accepted from a browser; use the CLI or an API client, and sign in to the web console with a personal token or your identity provider")
		}
		return p, nil
	}
	c, err := r.Cookie(s.sessionCookie())
	if err != nil || c.Value == "" {
		return nil, auth.ErrUnauthenticated
	}
	p, err := auth.AuthenticateSession(r.Context(), s.Svc.Store, c.Value)
	if err != nil {
		return nil, auth.ErrUnauthenticated
	}
	if !safeMethod(r.Method) {
		if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r) {
			return nil, service.Denied("cross-origin request refused")
		}
		if !auth.CSRFValid(c.Value, r.Header.Get(CSRFHeader)) {
			return nil, &service.Error{Code: service.CodePolicyDenied, Status: 403, Message: "missing or invalid CSRF token: send the session's csrf_token in the " + CSRFHeader + " header"}
		}
	}
	return p, nil
}

// sameOrigin reports whether an Origin header names the host the request was sent to.
func sameOrigin(origin string, r *http.Request) bool {
	_, host, ok := strings.Cut(origin, "://")
	return ok && strings.EqualFold(host, r.Host)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, value string, exp time.Time) {
	c := &http.Cookie{Name: s.sessionCookie(), Value: value, Path: "/", HttpOnly: true, Secure: s.SecureCookies, SameSite: http.SameSiteStrictMode}
	if value == "" {
		c.MaxAge = -1
		c.Expires = time.Unix(1, 0)
	} else {
		c.Expires = exp
		c.MaxAge = max(1, int(time.Until(exp).Seconds()))
	}
	http.SetCookie(w, c)
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.SessionRequest](s, w, r)
	if !ok {
		return
	}
	secret, sess, err := s.Svc.CreateSession(r.Context(), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.setSessionCookie(w, secret, sess.ExpiresAt)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, sess)
}

func (s *Server) currentSession(w http.ResponseWriter, r *http.Request) {
	p := auth.From(r.Context())
	c, err := r.Cookie(s.sessionCookie())
	if p == nil || p.Via != auth.ViaSession || err != nil {
		s.fail(w, r, service.NotFound())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, service.Session{ID: p.TokenID, Subject: p.Subject, Projects: p.Projects, Origin: "session", ExpiresAt: p.ExpiresAt, CSRFToken: auth.CSRFToken(c.Value)})
}

func (s *Server) endSession(w http.ResponseWriter, r *http.Request) {
	err := s.Svc.EndSession(r.Context())
	if err == nil {
		s.setSessionCookie(w, "", time.Time{})
	}
	s.respond(w, r, 200, map[string]bool{"ended": err == nil}, err)
}

// tokenView is a token as the API shows it: the stored hash is never part of a response (the
// shallower Hash field shadows the embedded one and is always empty).
type tokenView struct {
	domain.APIToken
	Hash string `json:"hash,omitempty"`
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	paged(s, w, r, func(x tokenView) string { return x.ID }, func() ([]tokenView, error) {
		v, err := s.Svc.ListTokens(r.Context(), r.URL.Query().Get("subject"))
		items := make([]tokenView, 0, len(v))
		for _, t := range v {
			items = append(items, tokenView{APIToken: t})
		}
		return items, err
	})
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.RevokeToken(r.Context(), pp(r, "token"))
	s.respond(w, r, 200, tokenView{APIToken: v}, err)
}

func (s *Server) getPolicy(w http.ResponseWriter, r *http.Request) {
	v, err := s.Svc.GetPolicy(r.Context(), pp(r, "project"))
	s.respond(w, r, 200, v, err)
}

func (s *Server) getPolicyVersion(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(pp(r, "version"))
	if err != nil || n < 0 {
		s.fail(w, r, service.NotFound())
		return
	}
	v, err := s.Svc.GetPolicyVersion(r.Context(), pp(r, "project"), n)
	s.respond(w, r, 200, v, err)
}

func (s *Server) setPolicy(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.PolicyUpdate](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.SetPolicy(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 200, v, err)
}

func (s *Server) breakGlass(w http.ResponseWriter, r *http.Request) {
	in, ok := body[service.BreakGlassRequest](s, w, r)
	if !ok {
		return
	}
	v, err := s.Svc.BreakGlass(r.Context(), pp(r, "project"), in)
	s.respond(w, r, 201, v, err)
}
