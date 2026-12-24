package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// The original labelled suite (v1) stays pinned by its original lock: the relabelled suite is a
// new version with its own lock, so the historical evidence is never regenerated.
func TestLabelledV1IsPinnedByItsOriginalLock(t *testing.T) {
	const original = "sha256:1dde804591a101085c6c260c2475dc0f96f8e58f5f774878ad950eef824936b1"
	got := holdoutDigest(labelledV1.Scenarios())
	lock, err := os.ReadFile("../holdout.lock")
	if err != nil || strings.TrimSpace(string(lock)) != original || got != original {
		t.Fatalf("labelled v1 digest %s, lock %q: v1 and benchmarks/holdout.lock must not change", got, strings.TrimSpace(string(lock)))
	}
	if labelledV1.Lock != "benchmarks/holdout.lock" {
		t.Fatalf("labelled v1 lock path changed: %s", labelledV1.Lock)
	}
}

func TestLabelledV2IsPinnedByItsOwnLock(t *testing.T) {
	if labelledV2.Lock == labelledV1.Lock {
		t.Fatal("labelled v2 must have its own lock file")
	}
	got := holdoutDigest(labelledV2.Scenarios())
	lock, err := os.ReadFile("../" + strings.TrimPrefix(labelledV2.Lock, "benchmarks/"))
	if err != nil || strings.TrimSpace(string(lock)) != got {
		t.Fatalf("labelled v2 digest %s does not match %s (%v)", got, labelledV2.Lock, err)
	}
	if got == holdoutDigest(labelledV1.Scenarios()) {
		t.Fatal("labelled v2 holdout digest equals v1: the relabel is missing")
	}
}

// §8.3: when a known source is incomplete the result is SOURCE_GAP before any comparison, so in
// a partial_feed case every entity that needs the partly read warehouse feed is SOURCE_GAP,
// including records whose present values agree (owner decision 2026-12-24, D-006-17).
func TestLabelledV2LabelsWholePartialFeedSourceGap(t *testing.T) {
	n := 0
	for _, s := range labelledV2.Scenarios() {
		if s.Variant != "partial_feed" {
			continue
		}
		n++
		for id, c := range s.Truth.Categories {
			if c != "SOURCE_GAP" {
				t.Fatalf("%s %s labelled %s, want SOURCE_GAP", s.ID, id, c)
			}
		}
	}
	if n != 7 {
		t.Fatalf("%d partial_feed cases, want 7 (5 public + 2 holdout)", n)
	}
}

// v2 differs from v1 only in the partial_feed truth labels: same cases, ids, seeds, data,
// source specs, rules and every other label.
func TestLabelledV2ChangesOnlyPartialFeedLabels(t *testing.T) {
	v1, v2 := labelledV1.Scenarios(), labelledV2.Scenarios()
	if len(v1) != 104 || len(v2) != len(v1) {
		t.Fatalf("case counts v1=%d v2=%d, want 104", len(v1), len(v2))
	}
	changed := 0
	for i := range v1 {
		a, b := *v1[i], *v2[i]
		if a.Variant != "partial_feed" && !reflect.DeepEqual(a.Truth, b.Truth) {
			t.Fatalf("%s (%s): truth changed outside partial_feed", a.ID, a.Variant)
		}
		if !reflect.DeepEqual(a.Truth, b.Truth) {
			changed++
		}
		a.Truth, b.Truth = Truth{}, Truth{}
		if string(digest(&a)) != string(digest(&b)) {
			t.Fatalf("%s: inputs differ between v1 and v2", a.ID)
		}
	}
	if changed != 7 {
		t.Fatalf("%d cases relabelled, want 7", changed)
	}
}

func TestDefaultLabelledSuiteIsV2AndV1StaysRunnable(t *testing.T) {
	for name, want := range map[string]labelledSuite{"labelled": labelledV2, "labelled-v2": labelledV2, "labelled-v1": labelledV1} {
		got, ok := labelledSuiteByName(name)
		if !ok || got.Version != want.Version {
			t.Fatalf("suite %q -> %q (ok=%v), want %q", name, got.Version, ok, want.Version)
		}
	}
	if _, ok := labelledSuiteByName("labelled-v9"); ok {
		t.Fatal("unknown labelled version accepted")
	}
	if labelledV1.Artifact == labelledV2.Artifact {
		t.Fatal("v1 and v2 artifacts must have distinct names")
	}
}
