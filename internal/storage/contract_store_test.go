package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// errStoreInjected is the error a storeFaultStore returns from the call it was told to fail.
var errStoreInjected = errors.New("injected store failure")

// storeFaultStore wraps a Store, numbers every call the contract makes and fails one of them.
type storeFaultStore struct {
	Store
	calls  []string
	failAt int // 1-based call number to fail; 0 fails nothing
	// listForever makes every cross-project listing report another page.
	listForever bool
}

func (f *storeFaultStore) hit(name string) bool {
	f.calls = append(f.calls, name)
	return len(f.calls) == f.failAt
}

func (f *storeFaultStore) Create(ctx context.Context, kind, project, id string, v any) error {
	if f.hit("Create") {
		return errStoreInjected
	}
	return f.Store.Create(ctx, kind, project, id, v)
}

func (f *storeFaultStore) Put(ctx context.Context, kind, project, id string, v any) error {
	if f.hit("Put") {
		return errStoreInjected
	}
	return f.Store.Put(ctx, kind, project, id, v)
}

func (f *storeFaultStore) Update(ctx context.Context, kind, project, id string, out any, fn func() error) error {
	if f.hit("Update") {
		return errStoreInjected
	}
	return f.Store.Update(ctx, kind, project, id, out, fn)
}

func (f *storeFaultStore) Get(ctx context.Context, kind, project, id string, out any) error {
	if f.hit("Get") {
		return errStoreInjected
	}
	return f.Store.Get(ctx, kind, project, id, out)
}

func (f *storeFaultStore) List(ctx context.Context, kind, project string, q ListQuery, out any) (string, error) {
	if f.hit("List") {
		return "", errStoreInjected
	}
	next, err := f.Store.List(ctx, kind, project, q, out)
	if f.listForever && project == "*" {
		return "more", err
	}
	return next, err
}

func (f *storeFaultStore) AppendEvents(ctx context.Context, project string, evs []domain.LedgerEvent) (LedgerResult, error) {
	if f.hit("AppendEvents") {
		return LedgerResult{}, errStoreInjected
	}
	return f.Store.AppendEvents(ctx, project, evs)
}

func (f *storeFaultStore) ListEvents(ctx context.Context, project string, flt EventFilter) ([]domain.LedgerEvent, error) {
	if f.hit("ListEvents") {
		return nil, errStoreInjected
	}
	return f.Store.ListEvents(ctx, project, flt)
}

func (f *storeFaultStore) PurgeEvents(ctx context.Context, project, source string, seqs []int64) (int, error) {
	if f.hit("PurgeEvents") {
		return 0, errStoreInjected
	}
	return f.Store.PurgeEvents(ctx, project, source, seqs)
}

func (f *storeFaultStore) CommitCheckpoint(ctx context.Context, project string, cp domain.Checkpoint, expectedSeq int64) error {
	if f.hit("CommitCheckpoint") {
		return errStoreInjected
	}
	return f.Store.CommitCheckpoint(ctx, project, cp, expectedSeq)
}

func (f *storeFaultStore) AcquireLease(ctx context.Context, name, owner string, ttl time.Duration) (bool, error) {
	if f.hit("AcquireLease") {
		return false, errStoreInjected
	}
	return f.Store.AcquireLease(ctx, name, owner, ttl)
}

func (f *storeFaultStore) ReleaseLease(ctx context.Context, name, owner string) error {
	if f.hit("ReleaseLease") {
		return errStoreInjected
	}
	return f.Store.ReleaseLease(ctx, name, owner)
}

func (f *storeFaultStore) AppendAudit(ctx context.Context, e domain.AuditEvent) (domain.AuditEvent, error) {
	if f.hit("AppendAudit") {
		return domain.AuditEvent{}, errStoreInjected
	}
	return f.Store.AppendAudit(ctx, e)
}

func (f *storeFaultStore) ListAudit(ctx context.Context, project string, afterSeq int64, limit int) ([]domain.AuditEvent, error) {
	if f.hit("ListAudit") {
		return nil, errStoreInjected
	}
	return f.Store.ListAudit(ctx, project, afterSeq, limit)
}

func (f *storeFaultStore) ClaimIdempotency(ctx context.Context, scope, key, inputHash, jobID string) (string, error) {
	if f.hit("ClaimIdempotency") {
		return "", errStoreInjected
	}
	return f.Store.ClaimIdempotency(ctx, scope, key, inputHash, jobID)
}

func (f *storeFaultStore) Backup(ctx context.Context, w io.Writer) error {
	if f.hit("Backup") {
		return errStoreInjected
	}
	return f.Store.Backup(ctx, w)
}

func (f *storeFaultStore) Restore(ctx context.Context, r io.Reader) error {
	if f.hit("Restore") {
		return errStoreInjected
	}
	return f.Store.Restore(ctx, r)
}

// storeContractT records the first contract failure and stops the suite like t.Fatal does.
type storeContractT struct{ failed string }

type storeContractStop struct{}

func (c *storeContractT) Helper() {}
func (c *storeContractT) Fatal(args ...any) {
	c.failed = fmt.Sprint(args...)
	panic(storeContractStop{})
}
func (c *storeContractT) Fatalf(format string, args ...any) {
	c.failed = fmt.Sprintf(format, args...)
	panic(storeContractStop{})
}

// storeRunContract runs RunContract against f on a fresh in-memory store and returns the
// failure message ("" when the contract passed).
func storeRunContract(t *testing.T, f *storeFaultStore) string {
	t.Helper()
	mem, err := NewFileStore("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mem.Close() })
	f.Store = mem
	ct := &storeContractT{}
	func() {
		defer func() {
			// A panic inside the suite fails the calling test as well, so it counts as reported.
			if r := recover(); r != nil {
				if _, ok := r.(storeContractStop); !ok {
					ct.failed = fmt.Sprint("panic: ", r)
				}
			}
		}()
		RunContract(ct, f)
	}()
	return ct.failed
}

// The storage contract is the acceptance test of every backend (spec §7): it must notice a
// backend that fails any operation it depends on. Each call the suite makes is failed in
// turn; a failure of every kind of call must be reported, and only a few failures that look
// like the expected outcome may pass unnoticed.
func TestStoreContractReportsEveryFailedCall(t *testing.T) {
	clean := &storeFaultStore{}
	if msg := storeRunContract(t, clean); msg != "" {
		t.Fatalf("contract must pass on the in-memory store: %s", msg)
	}
	calls := clean.calls
	if len(calls) < 1000 {
		t.Fatalf("contract made only %d calls", len(calls))
	}
	detected, undetected := 0, 0
	caught := map[string]bool{}
	for i, name := range calls {
		// Inside the bulk audit loop every call is alike: fail only the first and last.
		if name == "AppendAudit" && i > 0 && i+1 < len(calls) && calls[i-1] == "AppendAudit" && calls[i+1] == "AppendAudit" {
			continue
		}
		f := &storeFaultStore{failAt: i + 1}
		if msg := storeRunContract(t, f); msg != "" {
			detected++
			caught[name] = true
			continue
		}
		undetected++
	}
	for _, name := range calls {
		if !caught[name] {
			t.Errorf("no failed %s call was reported by the contract", name)
		}
	}
	// A failed call can look like the expected outcome (a refused lease, an empty listing),
	// so a handful may pass unnoticed; the rest must be reported.
	if detected < 40 || undetected > 8 {
		t.Fatalf("reported %d injected failures, missed %d", detected, undetected)
	}
}

// A backend whose cross-project listing never ends is reported instead of looping forever.
func TestStoreContractReportsEndlessPagination(t *testing.T) {
	msg := storeRunContract(t, &storeFaultStore{listForever: true})
	if msg != "pagination did not terminate" {
		t.Fatalf("want the pagination failure, got %q", msg)
	}
}
