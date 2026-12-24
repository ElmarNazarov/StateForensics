package sources

import (
	"strings"
	"testing"
)

// SF-FR-03, SF-FR-05, SF-FR-07: one JSON value per record, no silent repair.
func TestDecodeStrictRefusesTrailingDataInvalidUTF8AndDuplicateKeys(t *testing.T) {
	for in, want := range map[string]string{
		`{"id":"1"}{"id":"2"}`: "trailing",
		`{"id":"1"} x`:         "trailing",
		"{\"id\":\"\xff\"}":    "UTF-8",
		`{"id":"1","id":"2"}`:  "duplicate",
		`{"a":{"b":1,"b":2}}`:  "duplicate",
		`{"id":`:               "malformed",
	} {
		if _, err := decodeStrict([]byte(in)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("decodeStrict(%q) = %v, want error containing %q", in, err, want)
		}
	}
	v, err := decodeStrict([]byte(" {\"id\":\"1\",\"n\":12.50,\"l\":[1,2]} \n"))
	if err != nil {
		t.Fatal(err)
	}
	f, err := flattenStrict(v)
	if err != nil || *f["n"] != "12.50" || *f["l"] != "[1,2]" {
		t.Fatalf("flatten: %v %v", f, err)
	}
	if _, err := decodeStrictObject([]byte(`"scalar"`)); err == nil {
		t.Error("scalar accepted as an object")
	}
}

func TestFlattenStrictCollisionIsAnError(t *testing.T) {
	v, _ := decodeStrict([]byte(`{"a.b":"1","a":{"b":"2"}}`))
	for i := 0; i < 20; i++ {
		if _, err := flattenStrict(v); err == nil || !strings.Contains(err.Error(), "collision") {
			t.Fatalf("collision not refused: %v", err)
		}
	}
}
