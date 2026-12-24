package plugins

import "testing"

// Both ways a Go guest reports a refused memory.grow are a memory quota, not a plugin crash.
func TestOutOfMemoryRecognisesGoRuntimeMessages(t *testing.T) {
	for _, stderr := range []string{
		"fatal error: out of memory\n",
		"fatal error: runtime: cannot allocate memory\n\nruntime stack:\n",
	} {
		if !outOfMemory(stderr, nil) {
			t.Errorf("not recognised as out of memory: %q", stderr)
		}
	}
	if outOfMemory("panic: synthetic crash\n", nil) {
		t.Error("a crash is not out of memory")
	}
}
