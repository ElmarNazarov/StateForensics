package main

import (
	"fmt"
	"io"

	"github.com/stateforensics/stateforensics/internal/service"
)

// printCorrelation prints the server's request id and correlation ref (trace id) of a failed
// call, so a user can quote both when reporting it; the same ids are in the server logs.
func printCorrelation(w io.Writer, e *service.Error) {
	if e.RequestID != "" {
		fmt.Fprintf(w, "  request_id: %s\n", e.RequestID)
	}
	if e.CorrelationRef != "" {
		fmt.Fprintf(w, "  correlation_ref: %s\n", e.CorrelationRef)
	}
}

// doctorLevel renders a doctor check's level (servers before levels only set ok).
func doctorLevel(c service.DoctorCheck) string {
	switch {
	case c.Level == service.LevelWarn:
		return "WARN"
	case !c.OK:
		return "FAIL"
	}
	return "ok"
}

// doctorHealthy is false when any check failed; warnings do not fail `doctor`.
func doctorHealthy(checks []service.DoctorCheck) bool {
	for _, c := range checks {
		if !c.OK {
			return false
		}
	}
	return true
}
