// Package contract runs every shared contract suite against every implementation from one
// place. The suites themselves live next to the code they specify (storage.RunContract,
// plugins.RunSuite, the lab SDK); this package only enumerates the implementations, so a new
// backend, sample plugin or lab profile is held to the same contract by adding it here.
package contract_test

import (
	"context"
	"testing"

	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/lab/sdk"
	"github.com/stateforensics/stateforensics/internal/plugins"
	"github.com/stateforensics/stateforensics/internal/plugins/plugintest"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

// SF-FR-38: the storage contract holds for the embedded file store, in memory and on disk
// (and on disk again after a restart over the data the suite wrote).
func TestStorageContractFileStore(t *testing.T) {
	t.Run("memory", func(t *testing.T) {
		s, err := storage.NewFileStore("")
		if err != nil {
			t.Fatal(err)
		}
		storage.RunContract(t, s)
	})
	t.Run("disk", func(t *testing.T) {
		dir := t.TempDir()
		s, err := storage.NewFileStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		storage.RunContract(t, s)
		var before, after []byte
		before = backup(t, s)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s2, err := storage.NewFileStore(dir)
		if err != nil {
			t.Fatalf("reopen after the contract run: %v", err)
		}
		defer s2.Close()
		after = backup(t, s2)
		if len(before) == 0 || stripTaken(before) != stripTaken(after) {
			t.Fatal("the store read back after a restart differs from what was written")
		}
	})
}

// SF-FR-38: the same contract on PostgreSQL, on a database of its own.
func TestPGStorageContract(t *testing.T) {
	dsn := harness.FreshPG(t, "contract")
	s, err := storage.NewPGStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	storage.RunContract(t, s)
}

// §17.2: the plugin contract suite passes, in the WebAssembly sandbox, for every sample
// plugin kind (transform and lab adapter) built from source.
func TestPluginConformanceEveryImplementation(t *testing.T) {
	for _, tc := range []struct {
		id       plugintest.Identity
		fixtures string
	}{{plugintest.TransformID, plugintest.TransformFixtures}, {plugintest.LabID, plugintest.LabFixtures}} {
		t.Run(tc.id.Name, func(t *testing.T) {
			dir := t.TempDir()
			h := &plugins.Host{Dir: dir, Runner: plugintest.Runner}
			m := plugintest.Install(t, dir, tc.id, plugintest.Build(t, tc.id), []byte(tc.fixtures))
			r, err := plugins.RunSuite(context.Background(), h, m)
			if err != nil {
				t.Fatal(err)
			}
			if !r.Passed || len(r.Cases) != len(plugins.SuiteCases) || r.Runner != "wasm" {
				t.Fatalf("%s: %+v", tc.id.Name, r)
			}
		})
	}
}

var catalog = map[string]bool{"replay_event": true, "regenerate_projection": true, "rerun_backfill": true, "compensating_event": true, "recompute_view": true, "manual_correction": true, "direct_state_mutation": true}

// §8.5 / SF-FR-29: every built-in lab fixture profile honours the adapter contract the lab
// SDK enforces, independently of its own adapter cases: adapter ids are unique and typed
// with a catalog kind and an idempotency class, every approved action kind has an adapter,
// manual correction and direct mutation never execute, an adapter the profile lacks is
// unsupported, an action on an entity the run does not hold is a conflict, and a keyed
// adapter refuses an action without an idempotency key, all without changing the run.
func TestLabFixtureContractEveryProfile(t *testing.T) {
	profiles := lab.Fixtures()
	if len(profiles) < 2 {
		t.Fatalf("want every lab profile, got %d", len(profiles))
	}
	for name, mk := range profiles {
		t.Run(name, func(t *testing.T) {
			p := mk()
			if p.Name == "" || p.FixtureVersion == "" || len(p.Adapters) == 0 {
				t.Fatalf("profile metadata: %q %q %d adapters", p.Name, p.FixtureVersion, len(p.Adapters))
			}
			kinds, ids := map[string]bool{}, map[string]bool{}
			for _, a := range p.Adapters {
				s := a.Spec()
				if s.ID == "" || ids[s.ID] {
					t.Errorf("adapter id %q empty or duplicated", s.ID)
				}
				ids[s.ID] = true
				if !catalog[s.Kind] {
					t.Errorf("%s: kind %q is not a catalog action kind", s.ID, s.Kind)
				}
				if s.Idempotency != "keyed" && s.Idempotency != "natural" && s.Idempotency != "unknown" {
					t.Errorf("%s: idempotency %q", s.ID, s.Idempotency)
				}
				if !s.NegativeControl {
					kinds[s.Kind] = true
				}
			}
			for _, k := range []string{"replay_event", "regenerate_projection", "rerun_backfill", "compensating_event", "recompute_view"} {
				if !kinds[k] {
					t.Errorf("no approved adapter for action kind %s", k)
				}
			}
			ent := sdk.EntityView{LogicalID: p.EntityType + ":lab-0000000000000001", EntityType: p.EntityType, Identity: "resolved", Sources: map[string]sdk.SourceState{}}
			run := sdk.NewTestRun(ent)
			digest := func() string {
				out := ""
				for src := range run.Entities[ent.LogicalID].Sources {
					out += sdk.VersionDigest(*run.Entities[ent.LogicalID], src)
				}
				return out
			}
			before := digest()
			act := sdk.Action{LogicalID: ent.LogicalID, IdempotencyKey: "k"}
			for _, adapter := range []string{"x.direct-state-mutation@1", "x.manual-correction@1"} {
				if _, err := sdk.Apply(p, run, adapter, act); sdk.Status(err) != 403 {
					t.Errorf("%s: want 403, got %v", adapter, err)
				}
			}
			if _, err := sdk.Apply(p, run, "x.not-implemented@1", act); sdk.Status(err) != 404 {
				t.Errorf("unimplemented adapter: want 404, got %v", err)
			}
			for _, a := range p.Adapters {
				s := a.Spec()
				if s.Kind == "manual_correction" {
					if _, err := sdk.Apply(p, run, s.ID, act); sdk.Status(err) != 403 {
						t.Errorf("%s: manual correction executed: %v", s.ID, err)
					}
					continue
				}
				if _, err := sdk.Apply(p, run, s.ID, sdk.Action{LogicalID: p.EntityType + ":lab-ffffffffffffffff", IdempotencyKey: "k"}); sdk.Status(err) != 409 {
					t.Errorf("%s: absent entity: want 409, got %v", s.ID, err)
				}
				if s.Idempotency == "keyed" {
					if _, err := sdk.Apply(p, run, s.ID, sdk.Action{LogicalID: ent.LogicalID}); sdk.Status(err) != 400 {
						t.Errorf("%s: keyed adapter without key: want 400, got %v", s.ID, err)
					}
				}
			}
			if digest() != before {
				t.Fatal("a refused action changed the run")
			}
		})
	}
}
