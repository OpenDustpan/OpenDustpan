package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// The temporary administrator of the recovery cases, and its access token.
const (
	tempSubject = "temp"
	tempToken   = "tok-temp"
)

// recoveryCaller is one caller of a disable that leaves no site administrator
// who can sign in.
type recoveryCaller struct {
	// state changes the temporary administrator, or is nil.
	state  func(t *testing.T, h LastingAdministratorHarness)
	name   string
	by     writer
	passes bool
}

// recoveryCallers returns the one caller that can make the disable, and each
// other one. Each refused case differs from the first case in one fact.
func recoveryCallers() []recoveryCaller {
	return []recoveryCaller{
		{
			name:   "a temporary administrator",
			by:     writer{subject: tempSubject, token: tempToken},
			passes: true,
			state:  nil,
		},
		{
			name: "a temporary administrator in maintenance mode",
			by:   writer{subject: tempSubject, token: tempToken}, passes: true, state: enterMaintenance,
		},
		{
			name:   "the site administrator of the provider",
			by:     writer{subject: "corp:keeper", token: "tok-keeper"},
			passes: false,
			state:  nil,
		},
		{
			name:   "another caller while a temporary administrator exists",
			by:     operator(),
			passes: false,
			state:  nil,
		},
		{
			name:   "another subject with the token",
			by:     writer{subject: "corp:keeper", token: tempToken},
			passes: false,
			state:  nil,
		},
		{name: "the subject with no token", by: writer{subject: tempSubject, token: ""}, passes: false, state: nil},
		{
			name:   "the subject with the token of another person",
			by:     writer{subject: tempSubject, token: "tok-keeper"},
			passes: false,
			state:  nil,
		},
		{
			name: "a record that ended", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE temp_admins SET ended_at_ms = 1 WHERE principal_id = 'prn-temp'`),
		},
		{
			name: "a record at its expiry", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE temp_admins SET expires_at_ms = 1791493200000 WHERE principal_id = 'prn-temp'`),
		},
		{
			name: "no record", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`DELETE FROM temp_admins WHERE principal_id = 'prn-temp'`),
		},
		{
			name: "a disabled person", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE principals SET disabled_at_ms = 1 WHERE id = 'prn-temp'`),
		},
		{
			name: "a deleted person", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE principals SET deleted_at_ms = 1 WHERE id = 'prn-temp'`),
		},
		{
			name: "a revoked token", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE access_tokens SET revoked_at_ms = 1 WHERE id = 'tok-temp'`),
		},
		{
			name: "a disabled token", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE access_tokens SET disabled_at_ms = 1 WHERE id = 'tok-temp'`),
		},
		{
			name: "a token at its expiry", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE access_tokens SET expires_at_ms = 1791493200000 WHERE id = 'tok-temp'`),
		},
	}
}

// recoveryGrantCallers returns the refused cases of the grant: the temporary
// administrator does not hold the role on the installation now.
func recoveryGrantCallers() []recoveryCaller {
	return []recoveryCaller{
		{
			name: "a revoked grant", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE grants SET revoked_at_ms = 1 WHERE id = 'grt-prn-temp'`),
		},
		{
			name: "a grant at its expiry", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE grants SET expires_at_ms = 1791493200000 WHERE id = 'grt-prn-temp'`),
		},
		{
			name: "a grant with a condition", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE grants SET condition = '{}' WHERE id = 'grt-prn-temp'`),
		},
		{
			name: "a grant on another object", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE grants SET object_kind = 'principal' WHERE id = 'grt-prn-temp'`),
		},
		{
			name: "a grant of another role", by: writer{subject: tempSubject, token: tempToken}, passes: false,
			state: seedExec(`UPDATE grants SET role = 'viewer' WHERE id = 'grt-prn-temp'`),
		},
	}
}

// seedRecovery makes the site administrator corp:keeper with the provider corp,
// and a temporary administrator with an access token.
func seedRecovery(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	seeds(seedPerson("corp:keeper"), seedProvider(true))(t, h)
	seedTempAdmin(t, h)
	h.ExecForTest(t, `INSERT INTO access_tokens
		(id, principal_id, name, kind, digest, created_at_ms, expires_at_ms, created_by)
		VALUES ('tok-keeper', 'prn-keeper', 'own', 'personal', 'sha256:keeper', 1, 9100000000000, 'test')`)
}

// seedTempAdmin makes a temporary administrator with an access token.
func seedTempAdmin(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	seedAdministrator(t, h, "prn-temp", tempSubject, false)
	h.ExecForTest(t, `INSERT INTO temp_admins (principal_id, subject, expires_at_ms, created_at_ms, created_by, reason)
		VALUES ('prn-temp', 'temp', 9100000000000, 1, 'host', 'recovery')`)
	h.ExecForTest(t, `INSERT INTO access_tokens
		(id, principal_id, name, kind, digest, created_at_ms, expires_at_ms, created_by)
		VALUES ('tok-temp', 'prn-temp', 'recovery', 'personal', 'sha256:temp', 1, 9100000000000, '@host')`)
}

// maintenanceStates is the part of the store that enters maintenance mode.
type maintenanceStates interface {
	SetStateIf(ctx context.Context, from, to maintenance.State) error
}

// enterMaintenance puts the installation in maintenance mode.
func enterMaintenance(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	states, ok := h.Store.(maintenanceStates)
	if !ok {
		t.Fatal("the store has no maintenance mode")
	}

	if err := states.SetStateIf(t.Context(), maintenance.StateNormal, maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}
}

// RunLastingAdministratorRecovery proves that only a temporary administrator
// that did not end, with its own live token, can disable the provider of the
// last site administrator that can sign in, and that it can make no other
// write of this kind.
func RunLastingAdministratorRecovery(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, tc := range slices.Concat(recoveryCallers(), recoveryGrantCallers()) {
		t.Run("recovery: "+tc.name, func(t *testing.T) {
			t.Parallel()
			runRecoveryCaller(t, newHarness(t), &tc)
		})
	}

	t.Run("recovery: a disable that leaves an administrator is a usual one", func(t *testing.T) {
		t.Parallel()

		h := newHarness(t)
		seedRecovery(t, h)
		seeds(seedOther("local:other", true), seedPasskey)(t, h)

		noneLeft, err := h.Providers.DisableProviderConfig(
			t.Context(),
			nextCorp(false),
			writer{subject: tempSubject, token: tempToken}.change("sign-in-provider:corp"),
			nil,
		)
		if err != nil || noneLeft {
			t.Fatalf("disable = %v, %v, want a usual disable", noneLeft, err)
		}
	})

	runRecoveryOtherWrites(t, newHarness)
}

// runRecoveryCaller runs the disable of one caller.
func runRecoveryCaller(t *testing.T, h LastingAdministratorHarness, tc *recoveryCaller) {
	t.Helper()
	seedRecovery(t, h)

	if tc.state != nil {
		tc.state(t, h)
	}

	noneLeft, err := h.Providers.DisableProviderConfig(
		t.Context(), nextCorp(false), tc.by.change("sign-in-provider:corp"), nil,
	)

	if !tc.passes {
		if noneLeft || !errors.Is(err, access.ErrLastSiteAdministrator) {
			t.Fatalf("disable = %v, %v, want access.ErrLastSiteAdministrator", noneLeft, err)
		}

		wantCorp(corpProvider(true))(t, h)

		return
	}

	if err != nil || !noneLeft {
		t.Fatalf("disable = %v, %v, want a disable that leaves no administrator", noneLeft, err)
	}

	wantCorp(nextCorp(false))(t, h)
	wantRecoveryEntry(t, h)
}

// runRecoveryOtherWrites proves that the temporary administrator has no
// exception for a write other than the disable.
func runRecoveryOtherWrites(t *testing.T, newHarness func(t *testing.T) LastingAdministratorHarness) {
	t.Helper()

	for _, w := range signInWrites() {
		if w.name == disableWrite {
			continue
		}

		t.Run("recovery: refused for a temporary administrator: "+w.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			w.seed(t, h)
			seedTempAdmin(t, h)

			by := writer{subject: tempSubject, token: tempToken}
			if err := w.run(t, h, by); !errors.Is(err, access.ErrLastSiteAdministrator) {
				t.Fatalf("write = %v, want access.ErrLastSiteAdministrator", err)
			}

			w.kept(t, h)
		})
	}
}

// wantRecoveryEntry fails unless the store holds one entry of the disable that
// names the rule.
func wantRecoveryEntry(t *testing.T, h LastingAdministratorHarness) {
	t.Helper()

	listing, err := h.Store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	found := slices.ContainsFunc(listing.Entries, func(e audit.Entry) bool {
		return e.Reason == session.ReasonNoAdministratorLeft && e.Subject == tempSubject && e.TokenID == tempToken &&
			e.Outcome == audit.OutcomeSuccess
	})
	if !found {
		t.Fatalf("entries = %+v, want one with the reason %q", listing.Entries, session.ReasonNoAdministratorLeft)
	}
}
