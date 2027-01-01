package serviceclasstest

import (
	"context"
	"crypto/sha256"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/principal"
)

// RunTokens runs the cases of the access tokens of an external service
// principal. They send each token straight to the store, with no check of the
// token service before it.
func RunTokens(t *testing.T, newHarness Factory) {
	t.Helper()

	runCases(t, newHarness, []suiteCase{
		{name: "the insert checks the kind of the principal", run: tokenKinds},
		{name: "the external service principals", run: tokenOwners},
		{name: "a token that no write of the store made", run: plantedTokens},
		{name: "the principals with a classification", run: classifiedPrincipals},
		{name: "a rotation checks the principal", run: tokenRotation},
		{name: "a request that started before the classification", run: tokenBefore},
		{name: "a request at the same time as the classification", run: tokenRace},
		{name: "a removal of the classification", run: tokenAfterRemoval},
	})
}

const (
	// localID is a person with no account.
	localID = "prn-local"
	// goneID is a deleted principal.
	goneID = "prn-gone"
	// tokenID is the token of the cases.
	tokenID = "tok-new"
	// storedRows counts the tokens of the store.
	storedRows = `SELECT COUNT(*) FROM access_tokens`
)

func allowIssue(context.Context, access.ReachReads) error { return nil }

func newToken(id, owner string, kind accesstoken.Kind) accesstoken.Token {
	var tok accesstoken.Token

	tok.ID, tok.PrincipalID, tok.Kind, tok.Name = id, owner, kind, id
	tok.CreatedAt, tok.ExpiresAt, tok.CreatedBy = suiteTime(), suiteTime().Add(time.Hour), adminName

	return tok
}

func createToken(ctx context.Context, h Harness, tok accesstoken.Token) error {
	return h.Records.CreateToken(
		ctx, tok, sha256.Sum256([]byte(tok.ID)), entryFor(accesstoken.TokenRef(tok.PrincipalID, tok.ID)), allowIssue,
	)
}

// addOwners stores one principal of each sort. The subject of the service
// principal of the API has the form of an account of a provider.
func addOwners(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	addAccount(t, h, adminID, "corp:admin", alice)
	addPrincipal(t, h, person(localID, "local:zoe"))
	addPrincipal(t, h, person(goneID, "local:gone"))
	h.ExecForTest(t, `UPDATE principals SET deleted_at_ms = 1 WHERE id = '`+goneID+`'`)

	robot := person(serviceID, "corp:robot")
	robot.Kind = principal.KindService
	addPrincipal(t, h, robot)
}

func tokenKinds(t *testing.T, h Harness) {
	t.Helper()
	addOwners(t, h)

	before := entries(t, h)

	for _, tc := range []struct {
		want  error
		owner string
		kind  accesstoken.Kind
	}{
		{owner: personID, kind: accesstoken.KindPersonal, want: accesstoken.ErrExternalOwner},
		{owner: personID, kind: accesstoken.KindService, want: accesstoken.ErrExternalOwner},
		{owner: personID, kind: accesstoken.KindJWTExchange, want: accesstoken.ErrExternalOwner},
		{owner: personID, kind: accesstoken.KindMTLSExchange, want: accesstoken.ErrExternalOwner},
		{owner: serviceID, kind: accesstoken.KindPersonal, want: accesstoken.ErrWrongKind},
		{owner: adminID, kind: accesstoken.KindService, want: accesstoken.ErrWrongKind},
		{owner: localID, kind: accesstoken.KindService, want: accesstoken.ErrWrongKind},
		{owner: goneID, kind: accesstoken.KindPersonal, want: accesstoken.ErrPrincipalNotFound},
		{owner: noID, kind: accesstoken.KindService, want: accesstoken.ErrPrincipalNotFound},
	} {
		err := createToken(t.Context(), h, newToken(tokenID, tc.owner, tc.kind))
		wantError(t, "a "+string(tc.kind)+" token of "+tc.owner, err, tc.want)
	}

	wantCount(t, h, "tokens after the refusals", storedRows, 0)
	wantNoEntry(t, h, before)

	for owner, kind := range map[string]accesstoken.Kind{
		serviceID: accesstoken.KindService, adminID: accesstoken.KindPersonal, localID: accesstoken.KindPersonal,
	} {
		if err := createToken(t.Context(), h, newToken("tok-"+owner, owner, kind)); err != nil {
			t.Errorf("a %s token of %s: %v", kind, owner, err)
		}
	}

	wantError(t, "a taken ID", createToken(t.Context(), h, newToken("tok-"+localID, localID, accesstoken.KindPersonal)),
		accesstoken.ErrAlreadyExists)
}

func tokenOwners(t *testing.T, h Harness) {
	t.Helper()
	addOwners(t, h)

	for id, want := range map[string]bool{personID: true, serviceID: false, adminID: false, localID: false} {
		if got, err := h.Records.OwnerIsExternal(t.Context(), id); err != nil || got != want {
			t.Errorf("%s is external = %v, %v; want %v", id, got, err, want)
		}
	}

	for _, id := range []string{noID, goneID} {
		external, err := h.Records.OwnerIsExternal(t.Context(), id)
		wantError(t, "the owner "+id, err, accesstoken.ErrPrincipalNotFound)

		if external {
			t.Errorf("%s is external", id)
		}
	}
}

// plantedTokens stores one live token of each owner, as a changed restore could.
// The lookup of each token tells whether its owner is external, so that the
// token service refuses it.
func plantedTokens(t *testing.T, h Harness) {
	t.Helper()
	addOwners(t, h)

	for id, want := range map[string]struct {
		kind     principal.Kind
		external bool
	}{
		personID:  {kind: principal.KindService, external: true},
		serviceID: {kind: principal.KindService, external: false},
		adminID:   {kind: principal.KindPerson, external: false},
		localID:   {kind: principal.KindPerson, external: false},
	} {
		digest := accesstoken.Digest(sha256.Sum256([]byte(id)))
		h.ExecForTest(t, `INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms)
			VALUES ('tok-`+id+`', '`+id+`', 'old', 'service', '`+digest.String()+`', 1, 9000000000000)`)

		m, err := h.Records.GetTokenByDigest(t.Context(), digest)
		if err != nil || m.Owner.ID != id || m.Owner.Kind != want.kind || m.Owner.External != want.external {
			t.Errorf("owner of the token of %s = %+v, %v; want %+v", id, m.Owner, err, want)
		}
	}
}

// classifiedPrincipals reads the classification alone. A row of an account that
// is a person again has no classification.
func classifiedPrincipals(t *testing.T, h Harness) {
	t.Helper()
	addOwners(t, h)

	wantClassified(t, h, personID)

	h.ExecForTest(t, `UPDATE external_principals
		SET classification_rule_id = '', classified_at_ms = 0, classified_by = ''`)
	wantClassified(t, h)
}

// wantClassified checks that the principals classified have a classification and
// that no other principal of addOwners has one.
func wantClassified(t *testing.T, h Harness, classified ...string) {
	t.Helper()

	for _, id := range []string{personID, serviceID, adminID, localID, goneID, noID, ""} {
		want := slices.Contains(classified, id)
		if got, err := h.Store.IsClassified(t.Context(), id); err != nil || got != want {
			t.Errorf("%q is classified = %v, %v; want %v", id, got, err, want)
		}
	}
}

// tokenRotation stores a service token of an external service principal, as a
// restore could, and rotates it.
func tokenRotation(t *testing.T, h Harness) {
	t.Helper()
	addOwners(t, h)
	h.ExecForTest(t, `INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms)
		VALUES ('tok-old', '`+personID+`', 'old', 'service', 'd-old', 1, 9000000000000)`)

	before := entries(t, h)
	next := newToken(tokenID, personID, accesstoken.KindService)

	err := h.Records.RotateToken(
		t.Context(),
		accesstoken.Replacement{
			OldEndsAt: suiteTime(), OldID: "tok-old", Next: next, Digest: sha256.Sum256([]byte(tokenID)),
		},
		entryFor(accesstoken.TokenRef(personID, "tok-old")), allowIssue,
	)
	wantError(t, "a rotation", err, accesstoken.ErrExternalOwner)
	wantCount(t, h, "tokens", storedRows, 1)
	wantCount(t, h, "replaced tokens", storedRows+` WHERE replaced_by <> ''`, 0)
	wantNoEntry(t, h, before)
}

// tokenBefore makes the token of a person, classifies the person, and then
// writes the token: the order of a request that passed each check before the
// classification.
func tokenBefore(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	addRule(t, h, svcGlob)

	tok := newToken(tokenID, personID, accesstoken.KindPersonal)
	signIn(t, h, personSubject, svcName)

	wantError(t, "the late token", createToken(t.Context(), h, tok), accesstoken.ErrExternalOwner)
	wantCount(t, h, "tokens", storedRows, 0)
}

// tokenRace writes a personal token and classifies its person at the same
// time. In each order, no personal token lives after both.
func tokenRace(t *testing.T, h Harness) {
	t.Helper()
	addRule(t, h, svcGlob)

	for i := range 10 {
		n := strconv.Itoa(i)
		id, subject := "prn-race"+n, "corp:race"+n
		addAccount(t, h, id, subject, "race"+n)

		var (
			wg                 sync.WaitGroup
			tokenErr, classErr error
		)

		wg.Go(func() {
			tokenErr = createToken(t.Context(), h, newToken("tok-race"+n, id, accesstoken.KindPersonal))
		})
		wg.Go(func() {
			_, classErr = h.Store.ClassifyOnSignIn(
				t.Context(), subject, attempt("svc-race"+n), serviceclass.DecideSignIn, entry(),
			)
		})
		wg.Wait()

		if classErr != nil {
			t.Fatalf("classification: %v", classErr)
		}

		if tokenErr != nil {
			wantError(t, "the token", tokenErr, accesstoken.ErrExternalOwner)
		}

		wantKind(t, h, id, principal.KindService)
		wantCount(t, h, "live personal tokens", liveAccess+`'`+id+`'`, 0)
	}
}

func tokenAfterRemoval(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	addAccount(t, h, adminID, "corp:admin", alice)

	if _, err := h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), allow); err != nil {
		t.Fatalf("remove the classification: %v", err)
	}

	wantError(t, "a service token of the person",
		createToken(t.Context(), h, newToken(tokenID, personID, accesstoken.KindService)), accesstoken.ErrWrongKind)

	if err := createToken(t.Context(), h, newToken(tokenID, personID, accesstoken.KindPersonal)); err != nil {
		t.Errorf("a personal token of the person: %v", err)
	}
}
