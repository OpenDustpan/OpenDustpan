package serviceclasstest

import (
	"context"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

func personCases() []suiteCase {
	return []suiteCase{
		{name: "get", run: personGet},
		{name: "the owner of a classified principal", run: personOwner},
		{name: "a removal makes a person again", run: personAgain},
		{name: "a removal that the store refuses", run: personRefused},
		{name: "the check of a removal reads its transaction", run: personCheck},
		{name: "a removal of values that are not valid", run: personBadRow},
		{name: "a removal revokes the planted tokens", run: personPlantedTokens},
		{name: "a removal of the values of a person keeps the tokens", run: personKeepsTokens},
		{name: "a write with no valid entry changes no principal", run: personNoEntry},
	}
}

func allow(context.Context, access.ReachReads, string) error { return nil }

func personGet(t *testing.T, h Harness) {
	t.Helper()
	addPrincipal(t, h, person(personID, personSubject))
	addPrincipal(t, h, person("prn-local", "local:zoe"))

	if f := getExternal(t, h, personID); f.Username != "" || f.SignedIn || !f.Classification.IsZero() {
		t.Errorf("record of an administrator = %+v, want no external values", f)
	}

	for _, id := range []string{noID, "prn-local", personSubject} {
		_, err := h.Store.GetExternalPrincipal(t.Context(), id)
		wantError(t, "get "+id, err, serviceclass.ErrPrincipalNotFound)
	}
}

// addClassified stores one classified account.
func addClassified(t *testing.T, h Harness) {
	t.Helper()
	addRule(t, h, svcGlob)
	addAccount(t, h, personID, personSubject, svcName)
	wantKind(t, h, personID, principal.KindService)
}

func personOwner(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	addAccount(t, h, adminID, "corp:admin", "admin")

	if err := h.Store.SetExternalOwner(t.Context(), personID, adminID, entry()); err != nil {
		t.Fatalf("set the owner: %v", err)
	}

	if f := getExternal(t, h, personID); f.OwnerID != adminID || f.Classification.IsZero() {
		t.Errorf("principal = %+v, want the owner and the classification", f)
	}

	wantChanges(t, lastEntry(t, h, principal.Ref(personID)), change{key: keyOwner, old: "", value: adminID})

	owners := append(badOwners(t, h), personID)
	before := entries(t, h)

	for _, id := range owners {
		wantError(t, "owner "+id, h.Store.SetExternalOwner(t.Context(), personID, id, entry()),
			serviceclass.ErrOwnerInvalid)
	}

	wantError(t, "owner of a person", h.Store.SetExternalOwner(t.Context(), adminID, adminID, entry()),
		serviceclass.ErrNotClassified)
	wantError(t, "owner of a service principal of the API",
		h.Store.SetExternalOwner(t.Context(), serviceID, adminID, entry()), serviceclass.ErrNotClassified)
	wantError(t, "owner of no principal", h.Store.SetExternalOwner(t.Context(), noID, adminID, entry()),
		serviceclass.ErrPrincipalNotFound)

	wantNoEntry(t, h, before)

	if f := getExternal(t, h, personID); f.OwnerID != adminID {
		t.Errorf("owner = %q, want the first one", f.OwnerID)
	}

	if err := h.Store.SetExternalOwner(t.Context(), personID, "", entry()); err != nil {
		t.Fatalf("remove the owner: %v", err)
	}

	if f := getExternal(t, h, personID); f.OwnerID != "" {
		t.Errorf("owner = %q, want none", f.OwnerID)
	}
}

func personAgain(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	addAccount(t, h, adminID, "corp:admin", "admin")
	seedCredentials(t, h, personID)
	seedCodeFactor(t, h, personID, "tot-pending", "(1 = 1), (1 = 0)")

	rule := addRule(t, h, svcGlob)
	signIn(t, h, personSubject, svcName)

	if err := h.Store.SetExternalOwner(t.Context(), personID, adminID, entry()); err != nil {
		t.Fatalf("set the owner: %v", err)
	}

	factors, err := h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), allow)
	if err != nil || factors != 2 {
		t.Fatalf("remove = %d factors, %v; want 2", factors, err)
	}

	f := getExternal(t, h, personID)
	if f.Record.Kind != principal.KindPerson || !f.Classification.IsZero() || f.OwnerID != "" || f.Username != svcName {
		t.Errorf("principal = %+v, want a person with the username and no owner", f)
	}

	e := lastEntry(t, h, principal.Ref(personID))
	if e.Reason != reason(t).String() {
		t.Errorf("reason of the entry = %q", e.Reason)
	}

	wantChanges(
		t, e, change{key: keyKind, old: changeService, value: changePerson},
		change{key: "tokensRevoked", old: "", value: "0"}, change{key: keyRule, old: string(rule.ID()), value: ""},
		change{key: keyOwner, old: adminID, value: ""}, change{key: "signInFactors", old: "", value: "2"},
	)
	wantCount(t, h, "live sessions", liveSessions+`'prn-person'`, 0)
	wantCount(t, h, "live tokens", liveAccess+`'prn-person'`, 0)

	// The next sign-ins have a name that the rule matches, and the account stays
	// a person.
	for _, username := range []string{svcName, "svc-b"} {
		if r := signIn(t, h, personSubject, username); r.Decision.Outcome() != serviceclass.OutcomePerson {
			t.Errorf("outcome as %q = %v, want person", username, r.Decision.Outcome())
		}
	}

	_, err = h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), allow)
	wantError(t, "a second removal", err, serviceclass.ErrNotClassified)
}

func personRefused(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)

	service := person(serviceID, "corp:service")
	service.Kind = principal.KindService
	addPrincipal(t, h, service)

	before := entries(t, h)
	deny := func(context.Context, access.ReachReads, string) error { return errDenied }

	for _, tc := range []struct {
		want  error
		check serviceclass.Check
		name  string
		id    string
		why   serviceclass.Reason
	}{
		{name: "no reason", id: personID, why: serviceclass.Reason{}, check: allow, want: serviceclass.ErrReasonInvalid},
		{name: "no check", id: personID, why: reason(t), check: nil, want: serviceclass.ErrFunctionMissing},
		{name: "a check that refuses", id: personID, why: reason(t), check: deny, want: errDenied},
		{name: "no principal", id: noID, why: reason(t), check: allow, want: serviceclass.ErrPrincipalNotFound},
		{
			name: "a service principal of the API", id: serviceID, why: reason(t), check: allow,
			want: serviceclass.ErrNotClassified,
		},
	} {
		_, err := h.Store.RemoveClassification(t.Context(), tc.id, tc.why, entry(), tc.check)
		wantError(t, tc.name, err, tc.want)
	}

	wantNoEntry(t, h, before)
	wantKind(t, h, personID, principal.KindService)
	wantKind(t, h, serviceID, principal.KindService)

	if f := getExternal(t, h, personID); f.Classification.IsZero() {
		t.Error("a refused removal took the classification")
	}

	for _, text := range []string{"", " ", "a\nb", "a\u202eb", strings.Repeat("a", audit.MaxReasonLen+1)} {
		_, err := serviceclass.NewReason(text)
		wantError(t, "reason", err, serviceclass.ErrReasonInvalid)
	}

	if _, err := serviceclass.NewReason(strings.Repeat("é", audit.MaxReasonLen)); err != nil {
		t.Errorf("the longest reason: %v", err)
	}
}

func personCheck(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	addGrant(t, h, personID, access.RoleViewer)

	calls := 0
	check := func(ctx context.Context, r access.ReachReads, id string) error {
		calls++

		if id != personID || r == nil {
			t.Errorf("check of %q with the reads %v", id, r)
		}

		grants, err := r.GrantsOf(ctx, access.Subject{Kind: access.SubjectPrincipal, ID: id})
		if err != nil || len(grants) != 1 {
			t.Errorf("grants in the transaction = %d, %v; want 1", len(grants), err)
		}

		return nil
	}

	if _, err := h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), check); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if calls != 1 {
		t.Errorf("the store ran the check %d times, want 1", calls)
	}
}

func personBadRow(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	seedCredentials(t, h, personID)
	addRule(t, h, svcGlob)
	signIn(t, h, personSubject, svcName)
	h.ExecForTest(t, `UPDATE mfa_totp_factors SET disabled = (1 = 1)`)
	h.ExecForTest(t, `UPDATE external_principals SET owner_id = 'someone' WHERE principal_id = 'prn-person'`)

	factors, err := h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), allow)
	if err != nil || factors != 1 {
		t.Fatalf("remove = %d factors, %v; want the passkey that works", factors, err)
	}

	f := getExternal(t, h, personID)
	if f.Record.Kind != principal.KindPerson || f.Username != "" || f.OwnerID != "" || !f.Classification.IsZero() {
		t.Errorf("principal = %+v, want a person with no external values", f)
	}

	// The value that is not valid does not reach the audit log.
	for _, c := range lastEntry(t, h, principal.Ref(personID)).Changes {
		if c.New == "someone" || (c.Old != nil && *c.Old == "someone") {
			t.Errorf("the entry holds the value that is not valid: %+v", c)
		}
	}

	// A service principal with values and no rule is not one that a rule made.
	service := person(serviceID, "corp:service")
	service.Kind = principal.KindService
	addPrincipal(t, h, service)
	h.ExecForTest(t, `INSERT INTO external_principals
		(principal_id, username, classification_rule_id, classified_at_ms, classified_by, owner_id)
		VALUES ('prn-service', 'svc', '', 0, '', 'someone')`)

	_, err = h.Store.RemoveClassification(t.Context(), serviceID, reason(t), entry(), allow)
	wantError(t, "a service principal with no rule", err, serviceclass.ErrNotClassified)
	wantKind(t, h, serviceID, principal.KindService)
}

// personPlantedTokens removes a classification beside live tokens that no write
// of the store made. No token of the service principal works for the person.
func personPlantedTokens(t *testing.T, h Harness) {
	t.Helper()
	addClassified(t, h)
	addAccount(t, h, adminID, "corp:admin", "admin")
	plantToken(t, h, "tok-a", personID, "personal")
	plantToken(t, h, "tok-b", personID, "service")
	plantToken(t, h, "tok-c", adminID, "personal")

	if _, err := h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), allow); err != nil {
		t.Fatalf("remove: %v", err)
	}

	wantCount(t, h, "live tokens of the person", liveAccess+`'prn-person'`, 0)
	wantCount(t, h, "live tokens of another person", liveAccess+`'prn-admin'`, 1)
	wantTokensRevoked(t, lastEntry(t, h, principal.Ref(personID)), "2")
}

// personKeepsTokens removes values that are not valid from a principal that is a
// person. The person keeps the personal tokens.
func personKeepsTokens(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	plantToken(t, h, "tok-a", personID, "personal")
	h.ExecForTest(t, `UPDATE external_principals SET owner_id = 'someone' WHERE principal_id = 'prn-person'`)

	if _, err := h.Store.RemoveClassification(t.Context(), personID, reason(t), entry(), allow); err != nil {
		t.Fatalf("remove: %v", err)
	}

	wantCount(t, h, "live tokens of the person", liveAccess+`'prn-person'`, 1)
	wantTokensRevoked(t, lastEntry(t, h, principal.Ref(personID)), "")
}

// plantToken stores the live token id with one statement, as a changed restore
// could.
func plantToken(t *testing.T, h Harness, id, owner, kind string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO access_tokens (id, principal_id, name, kind, digest, created_at_ms, expires_at_ms)
		VALUES ('`+id+`', '`+owner+`', '`+id+`', '`+kind+`', 'd-`+id+`', 1, 9000000000000)`)
}

// wantTokensRevoked checks the number of the revoked tokens in e. An empty want
// means that e has no number.
func wantTokensRevoked(t *testing.T, e audit.Entry, want string) {
	t.Helper()

	got := ""

	for _, c := range e.Changes {
		if c.Key == "tokensRevoked" {
			got = c.New
		}
	}

	if got != want {
		t.Errorf("tokensRevoked = %q, want %q", got, want)
	}
}

func personNoEntry(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, "prn-alice", "corp:alice", alice)
	addClassified(t, h)
	addAccount(t, h, adminID, "corp:admin", "admin")

	bad := entry()
	bad.At = time.Time{}
	ctx := t.Context()

	_, err := h.Store.CreateOnSignIn(
		ctx, person("prn-new", "corp:new"), attempt("new"), serviceclass.DecideSignIn, bad,
	)
	wantError(t, "first sign-in", err, audit.ErrInvalidEntry)

	_, err = h.Store.ClassifyOnSignIn(ctx, "corp:alice", attempt("svc-b"), serviceclass.DecideSignIn, bad)
	wantError(t, "classification", err, audit.ErrInvalidEntry)
	wantError(t, "owner", h.Store.SetExternalOwner(ctx, personID, adminID, bad), audit.ErrInvalidEntry)

	_, err = h.Store.RemoveClassification(ctx, personID, reason(t), bad, allow)
	wantError(t, "removal", err, audit.ErrInvalidEntry)

	wantCount(t, h, "new accounts", `SELECT COUNT(*) FROM principals WHERE id = 'prn-new'`, 0)
	wantKind(t, h, "prn-alice", principal.KindPerson)
	wantKind(t, h, personID, principal.KindService)
}
