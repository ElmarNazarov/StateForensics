package sources

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
)

// ReadError is a read that could not happen at all, with a sanitized classification of the
// cause (Code: network, timeout, auth, tls; empty for a data or configuration problem).
type ReadError struct {
	Code string
	Msg  string
}

func (e *ReadError) Error() string { return e.Msg }

// InfraCode classifies a failed read: "network", "timeout", "auth" or "tls" for an
// infrastructure failure (reported as INFRA_ERROR, not as a data gap), "" for anything else
// (a missing file, malformed data, a cancelled job).
func InfraCode(err error) string {
	if err == nil || errors.Is(err, context.Canceled) {
		return ""
	}
	var re *ReadError
	if errors.As(err, &re) {
		return re.Code
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return "timeout"
	}
	var ne net.Error
	if errors.As(err, &ne) {
		if ne.Timeout() {
			return "timeout"
		}
		return "network"
	}
	msg := strings.ToLower(err.Error())
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(msg, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("x509:", "tls:", "certificate"):
		return "tls"
	case has("i/o timeout", "deadline exceeded", "timed out"):
		return "timeout"
	case has("password authentication failed", "access denied", "authentication failed", "sasl", "status 401", "status 403", "token request"):
		return "auth"
	case has("connection refused", "no such host", "network is unreachable", "connection reset", "unable to dial", "broken pipe", "no route to host"):
		return "network"
	}
	return ""
}

// httpStatusCode classifies an HTTP failure status for a read that returned nothing.
func httpStatusCode(status int, err error) string {
	switch {
	case status == 401 || status == 403:
		return "auth"
	case status == 429 || status >= 500:
		return "network"
	case status == 0:
		if c := InfraCode(err); c != "" {
			return c
		}
		return "network"
	}
	return ""
}
