package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/service"
)

// SF-FR-34: a failed CLI call prints the request id and correlation ref next to the error.
func TestPrintCorrelation(t *testing.T) {
	var b bytes.Buffer
	printCorrelation(&b, &service.Error{Code: service.CodeNotFound, RequestID: "req_1", CorrelationRef: "4bf92f3577b34da6a3ce929d0e0e4736"})
	if !strings.Contains(b.String(), "request_id: req_1") || !strings.Contains(b.String(), "correlation_ref: 4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Fatalf("output %q", b.String())
	}
	b.Reset()
	printCorrelation(&b, &service.Error{Code: service.CodeInvalidInput})
	if b.Len() != 0 {
		t.Fatalf("local errors print no ids: %q", b.String())
	}
}

// §17.4: doctor prints each check's level; warnings keep exit 0, any failure exits 5.
func TestDoctorLevelsAndExit(t *testing.T) {
	ok := service.DoctorCheck{Name: "cas", OK: true, Level: service.LevelOK}
	warn := service.DoctorCheck{Name: "lab", OK: true, Level: service.LevelWarn}
	fail := service.DoctorCheck{Name: "disk", OK: false, Level: service.LevelFail}
	legacy := service.DoctorCheck{Name: "engine", OK: false}
	for c, want := range map[service.DoctorCheck]string{ok: "ok", warn: "WARN", fail: "FAIL", legacy: "FAIL"} {
		if got := doctorLevel(c); got != want {
			t.Errorf("%s: level %q, want %q", c.Name, got, want)
		}
	}
	if !doctorHealthy([]service.DoctorCheck{ok, warn}) {
		t.Error("warnings must not fail doctor")
	}
	if doctorHealthy([]service.DoctorCheck{ok, warn, fail}) {
		t.Error("a failed check must fail doctor")
	}
}
