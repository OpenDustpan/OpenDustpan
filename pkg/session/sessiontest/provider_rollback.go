package sessiontest

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// RunProviderAuditRollback checks the writes that precede the audit append.
// A malformed entry would fail validation before the store writes anything.
// The trigger must refuse the insert of a valid entry instead.
func RunProviderAuditRollback(t *testing.T, s Store, breakAppends func() error) {
	t.Helper()

	ctx := t.Context()
	corp := newProviderConfig("corp")
	spare := newProviderConfig("spare")
	mustCreateProvider(t, s, corp)
	mustCreateProvider(t, s, spare)
	mustSubjectPrincipal(t, s, "prn-alice", "corp:alice")
	mustSession(t, s, newSession("ses-alice", "prn-alice", at(6)), digest(1))

	before := providerAuditCount(t, s)
	if err := breakAppends(); err != nil {
		t.Fatalf("install the audit trigger: %v", err)
	}

	fresh := newProviderConfig("fresh")
	checkAppendFailure(t, "create", s.CreateProviderConfig(ctx, fresh, providerEntry(fresh.ID, at(7)), allowReach))

	if _, err := s.GetProviderConfig(ctx, fresh.ID); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("get after the failed create = %v, want ErrProviderNotFound", err)
	}

	// A binding that survived the rollback would keep the first issuer.
	const other = "https://other.example"

	if got, err := s.BindProvider(ctx, fresh.ID, other, at(8)); err != nil || got != other {
		t.Fatalf("bind after the failed create = %q, %v, want %q", got, err, other)
	}

	change := corp
	change.Version, change.UpdatedAt, change.DisplayName = 2, at(9), "New name"
	checkAppendFailure(t, "update", s.UpdateProviderConfig(ctx, change, providerEntry(corp.ID, at(9)), nil, allowReach))
	checkStoredProvider(t, s, corp)

	off := corp
	off.Version, off.UpdatedAt, off.Enabled = 2, at(10), false
	_, err := s.DisableProviderConfig(ctx, off, providerEntry(corp.ID, at(10)), nil)
	checkAppendFailure(t, "disable", err)
	checkStoredProvider(t, s, corp)
	checkSessionActive(t, s, "ses-alice")

	checkAppendFailure(t, "delete", s.DeleteProviderConfig(ctx, spare.ID, providerEntry(spare.ID, at(11)), nil))
	checkStoredProvider(t, s, spare)

	if got := providerAuditCount(t, s); got != before {
		t.Fatalf("audit entries after the failed writes = %d, want %d", got, before)
	}
}

func checkAppendFailure(t *testing.T, operation string, err error) {
	t.Helper()

	if err == nil || !strings.Contains(err.Error(), "audit append broken by the test") {
		t.Fatalf("%s = %v, want the error of the audit trigger", operation, err)
	}
}

func checkStoredProvider(t *testing.T, s Store, want session.ProviderConfig) {
	t.Helper()

	got, err := s.GetProviderConfig(t.Context(), want.ID)
	if err != nil {
		t.Fatalf("get provider %s: %v", want.ID, err)
	}

	equalProviderConfig(t, got, want)
}

func providerAuditCount(t *testing.T, s Store) int {
	t.Helper()

	log, ok := s.(auditLister)
	if !ok {
		t.Fatal("the test needs a store with an audit log")
	}

	page, err := log.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.DefaultPageSize, Before: 0})
	if err != nil {
		t.Fatalf("read the audit log: %v", err)
	}

	return len(page.Entries)
}
