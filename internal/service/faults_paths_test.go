package service

import (
	"context"
	"errors"
	"sync"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// errPathsStore is the injected metadata store failure.
var errPathsStore = errors.New("injected store failure")

// pathsFaultStore wraps a store and fails selected operations per kind ("op:kind", for
// example "create:ruleset", "list:job", "get:schedule", "update:job", "put:x",
// "listevents:*", "append:*") while authorization keeps using the original store.
type pathsFaultStore struct {
	storage.Store
	mu   sync.Mutex
	fail map[string]error
}

// pathsFaults installs a fault store on s and returns it.
func pathsFaults(s *Service) *pathsFaultStore {
	f := &pathsFaultStore{Store: s.Store, fail: map[string]error{}}
	s.Store = f
	return f
}

func (f *pathsFaultStore) set(key string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.fail, key)
		return
	}
	f.fail[key] = err
}

func (f *pathsFaultStore) err(op, kind string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e, ok := f.fail[op+":"+kind]; ok {
		return e
	}
	return f.fail[op+":*"]
}

func (f *pathsFaultStore) Create(ctx context.Context, kind, project, id string, v any) error {
	if e := f.err("create", kind); e != nil {
		return e
	}
	return f.Store.Create(ctx, kind, project, id, v)
}

func (f *pathsFaultStore) Put(ctx context.Context, kind, project, id string, v any) error {
	if e := f.err("put", kind); e != nil {
		return e
	}
	return f.Store.Put(ctx, kind, project, id, v)
}

func (f *pathsFaultStore) Update(ctx context.Context, kind, project, id string, out any, fn func() error) error {
	if e := f.err("update", kind); e != nil {
		return e
	}
	return f.Store.Update(ctx, kind, project, id, out, fn)
}

func (f *pathsFaultStore) Get(ctx context.Context, kind, project, id string, out any) error {
	if e := f.err("get", kind); e != nil {
		return e
	}
	return f.Store.Get(ctx, kind, project, id, out)
}

func (f *pathsFaultStore) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	if e := f.err("list", kind); e != nil {
		return "", e
	}
	return f.Store.List(ctx, kind, project, q, out)
}

func (f *pathsFaultStore) ListEvents(ctx context.Context, project string, q storage.EventFilter) ([]domain.LedgerEvent, error) {
	if e := f.err("listevents", "*"); e != nil {
		return nil, e
	}
	return f.Store.ListEvents(ctx, project, q)
}

func (f *pathsFaultStore) CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error {
	if e := f.err("commit", "*"); e != nil {
		return e
	}
	return f.Store.CommitCheckpoint(ctx, project, cp, expectedSeq)
}

func (f *pathsFaultStore) AppendEvents(ctx context.Context, project string, evs []domain.LedgerEvent) (storage.LedgerResult, error) {
	if e := f.err("append", "*"); e != nil {
		return storage.LedgerResult{}, e
	}
	return f.Store.AppendEvents(ctx, project, evs)
}
