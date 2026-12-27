package principal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

func TestHousekeepingReserved(t *testing.T) {
	t.Parallel()
	svc, st := openPrincipalService(t, nil)
	putNamespacePrincipal(t, st, "prn-existing")
	ctx := t.Context()
	for _, subject := range []string{
		"housekeeping:", "housekeeping:x", "housekeeping:token-sweep", "housekeeping:x:y", "HouseKEEPING:x",
		// The subject that holds the lock of a restore.
		"housekeeping:restore",
	} {
		if err := principal.ValidateSubject(subject); !errors.Is(err, principal.ErrReservedSubject) {
			t.Errorf("validate %q: %v", subject, err)
		}
		checkReservedCreation(t, &svc, subject)
	}
	in := signIn("external:alice", true)
	in.Source = principal.SourceBuiltin
	if _, _, err := svc.SignInPrincipal(ctx, testEntry(), in); !errors.Is(err, principal.ErrReservedSubject) {
		t.Errorf("builtin sign-in: %v", err)
	}
	// The person exists, and the sign-in does not make one, so Validate and
	// the insert guard of the store do not run. Only the source check of
	// SignInPrincipal refuses it.
	if _, made, err := svc.SignInPrincipal(ctx, testEntry(), signIn("external:bob", true)); err != nil || !made {
		t.Fatalf("first sign-in: %t, %v", made, err)
	}
	in = signIn("external:bob", false)
	in.Source = principal.SourceBuiltin
	p, _, err := svc.SignInPrincipal(ctx, testEntry(), in)
	if !errors.Is(err, principal.ErrReservedSubject) || p.ID != "" {
		t.Errorf("builtin sign-in of an existing person: %q, %v", p.ID, err)
	}
	for _, subject := range []string{"housekeeping", "housekeeping-x", "external:housekeeping:x"} {
		if err := principal.ValidateSubject(subject); err != nil {
			t.Errorf("validate %q: %v", subject, err)
		}
	}
}

func TestHousekeepingGrantSurvivesDelete(t *testing.T) {
	t.Parallel()
	f := newSignInFixture(t)
	ctx := t.Context()
	purpose, ok := principal.HousekeepingPurposeNamed("token-sweep")
	if !ok {
		t.Fatal("missing token sweep")
	}
	holder := access.Subject{Kind: access.SubjectPrincipal, ID: purpose.ID()}
	before, err := f.store.GrantsOf(ctx, holder)
	if err != nil || len(before) != 1 {
		t.Fatalf("initial grants: %d, %v", len(before), err)
	}
	err = f.svc.DeletePrincipal(ctx, testEntry(), adminCaller(), holder.ID)
	if !errors.Is(err, principal.ErrReservedSubject) {
		t.Fatalf("delete: %v", err)
	}
	after, err := f.store.GrantsOf(ctx, holder)
	if err != nil || len(after) != 1 || after[0].ID != before[0].ID {
		t.Fatalf("grants after delete: %d, %v", len(after), err)
	}
	e := testEntry()
	e.At = time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC)
	e.Namespace, e.Kind, e.Outcome, e.Object = audit.ServerScope, audit.KindChange, audit.OutcomeSuccess, before[0].ID
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}
	err = f.store.RevokeGrant(ctx, before[0].ID, fence, e, nil)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	left, err := f.store.GrantsOf(ctx, holder)
	if err != nil || len(left) != 0 {
		t.Fatalf("grants after revoke: %d, %v", len(left), err)
	}
	if _, err = f.store.GetPrincipal(ctx, holder.ID); err != nil {
		t.Fatalf("principal after revoke: %v", err)
	}
}

// A store that accepts a delete cannot protect the service from a changed row.
type builtinDeleteStore struct{ principal.Store }

func (s builtinDeleteStore) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p, err := s.Store.GetPrincipal(ctx, id)
	p.Source = principal.SourceBuiltin
	return p, err
}

func (builtinDeleteStore) DeleteNamespacePrincipal(context.Context, string, namespace.Fence, audit.Entry) error {
	return nil
}

func (builtinDeleteStore) DeletePrincipal(context.Context, string, audit.Entry) error { return nil }

func TestHousekeepingDeleteBySource(t *testing.T) {
	t.Parallel()
	st := openStore(t)
	putNamespacePrincipal(t, st, "prn-ns")
	f := builtinDeleteStore{Store: st}
	svc, err := principal.NewService(principal.Config{
		Store: f, Guard: principal.AdminOnlyGuard{}, Namespaces: st,
		TempAdmins: nil, Tokens: nil, GroupReach: nil, Now: nil, NewID: nil,
	})
	if err != nil {
		t.Fatal(err)
	}
	e := testEntry()
	person := stored("prn-other", "ordinary")
	e.At, e.Namespace, e.Kind = person.CreatedAt, audit.ServerScope, audit.KindChange
	e.Outcome, e.Object = audit.OutcomeSuccess, principal.Ref(person.ID)
	if err = st.CreatePrincipal(t.Context(), person, e); err != nil {
		t.Fatal(err)
	}
	err = svc.DeletePrincipal(t.Context(), testEntry(), adminCaller(), "prn-other")
	if !errors.Is(err, principal.ErrReservedSubject) {
		t.Errorf("installation delete: %v", err)
	}
	err = svc.DeleteNamespacePrincipal(t.Context(), testEntry(), adminCaller(), "acme", "prn-ns")
	if !errors.Is(err, principal.ErrReservedSubject) {
		t.Errorf("namespace delete: %v", err)
	}
}

func TestIsBuiltinHousekeeping(t *testing.T) {
	t.Parallel()
	for _, purpose := range principal.HousekeepingPurposes() {
		p := stored(purpose.ID(), purpose.Subject())
		p.Source, p.Kind = principal.SourceBuiltin, principal.KindService
		if !principal.IsBuiltinHousekeeping(p) || p.Validate() != nil {
			t.Fatalf("invalid seed %s", purpose.Name())
		}
		for field, change := range map[string]func(*principal.Principal){
			"id":          func(p *principal.Principal) { p.ID = "prn-housekeeping-unknown" },
			"subject":     func(p *principal.Principal) { p.Subject = "housekeeping:unknown" },
			"kind":        func(p *principal.Principal) { p.Kind = principal.KindPerson },
			"source":      func(p *principal.Principal) { p.Source = principal.SourceOIDC },
			"namespace":   func(p *principal.Principal) { p.Namespace = "acme" },
			"break glass": func(p *principal.Principal) { p.BreakGlass = true },
		} {
			changed := p
			change(&changed)
			if principal.IsBuiltinHousekeeping(changed) || changed.Validate() == nil {
				t.Errorf("%s accepted a changed %s", purpose.Name(), field)
			}
		}
	}
}

func checkReservedCreation(t *testing.T, svc *principal.Service, subject string) {
	t.Helper()
	ctx := t.Context()
	for _, kind := range []principal.Kind{principal.KindPerson, principal.KindService, principal.KindWorkload} {
		_, err := svc.CreatePrincipal(
			ctx,
			testEntry(),
			principal.Input{Subject: subject, DisplayName: "", Kind: kind},
		)
		if !errors.Is(err, principal.ErrReservedSubject) {
			t.Errorf("create %s %q: %v", kind, subject, err)
		}
	}
	_, err := svc.CreateNamespacePrincipal(
		ctx,
		testEntry(),
		"acme",
		principal.NamespaceInput{Subject: subject, DisplayName: ""},
	)
	if !errors.Is(err, principal.ErrReservedSubject) {
		t.Errorf("namespace create %q: %v", subject, err)
	}
	for _, create := range []bool{false, true} {
		p, made, signErr := svc.SignInPrincipal(ctx, testEntry(), signIn(subject, create))
		if !errors.Is(signErr, principal.ErrReservedSubject) || made || p.ID != "" {
			t.Errorf("sign in %q, create %t: %v", subject, create, signErr)
		}
	}
}
