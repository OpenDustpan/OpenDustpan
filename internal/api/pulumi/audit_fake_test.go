package pulumi_test

import (
	"bytes"
	"context"
	"errors"
	"sync"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// testAudit keeps the entries of a handler in memory, for the tests that do
// not read them. It checks each entry with audit.Entry.Validate, as the
// stores do.
func newTestAudit() *testAudit {
	return &testAudit{mu: sync.Mutex{}, entries: nil, broken: false, lost: 0, logs: bytes.Buffer{}}
}

type testAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
	// logs is the log of the handler of newUpdateFixtureWithAuthenticator.
	logs bytes.Buffer
	// lost counts the lost entries that the handler of that fixture reported.
	lost int
	// broken makes each append fail.
	broken bool
}

// errAuditBroken is the failure of a broken testAudit.
var errAuditBroken = errors.New("the test broke the audit store")

var (
	_ audit.Store       = (*testAudit)(nil)
	_ audit.ServerStore = (*testAudit)(nil)
)

func (a *testAudit) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}

	if e.Namespace != fence.Namespace {
		return audit.Entry{}, audit.ErrInvalidEntry
	}

	if a.isBroken() {
		return audit.Entry{}, errAuditBroken
	}

	return a.keep(e), nil
}

func (a *testAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}

	return a.keep(e), nil
}

func (a *testAudit) List(context.Context, namespace.Name, audit.Page) (audit.Listing, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return audit.Listing{Entries: append([]audit.Entry(nil), a.entries...), More: false}, nil
}

func (a *testAudit) Check(context.Context, namespace.Name) (audit.CheckResult, error) {
	return audit.CheckResult{Checked: 0, BadSequence: 0, Unchained: 0, Valid: true}, nil
}

func (a *testAudit) keep(e audit.Entry) audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	e.Sequence = int64(len(a.entries)) + 1
	a.entries = append(a.entries, e)

	return e
}

// orTestAudit answers s, or a fresh testAudit when s is nil: a handler never
// runs without an audit store.
//
//nolint:ireturn // The tests pass the port: they hold a real store or a fake.
func orTestAudit(s audit.Store) audit.Store {
	if s == nil {
		return newTestAudit()
	}

	return s
}

// breakStore makes each later append fail.
func (a *testAudit) breakStore() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.broken = true
}

// lose is the OnAuditFailure of the handler.
func (a *testAudit) lose() {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.lost++
}

// isBroken reports whether breakStore ran.
func (a *testAudit) isBroken() bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.broken
}
