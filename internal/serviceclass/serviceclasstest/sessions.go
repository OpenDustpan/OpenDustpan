package serviceclasstest

import (
	"context"
	"crypto/sha256"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// SignInRecords is each port that writes a session or a sign-in factor.
type SignInRecords interface {
	session.Store
	session.AlertStore
	session.ProviderSessionStore
	session.ProviderConfigStore
	mfa.PasskeyStore
	mfa.PendingStore
	mfa.RecoveryCodeStore
	stepup.TOTPStore
}

// SessionFactory returns the harness of a fresh store, and the store as the
// writer of the sessions and the factors.
type SessionFactory func(t *testing.T) (Harness, SignInRecords)

// RunNoSession sends a session, a sign-in factor and a break-glass mark of an
// external service principal straight to the store, with no check of a service
// before it.
func RunNoSession(t *testing.T, newStore SessionFactory) {
	t.Helper()

	for _, tc := range []struct {
		run  func(t *testing.T, h Harness, s SignInRecords)
		name string
	}{
		{name: "each write of a session", run: sessionWrites},
		{name: "each write of a factor", run: factorWrites},
		{name: "a pending second factor from before the classification", run: pendingBefore},
		{name: "the break-glass mark", run: breakGlassMark},
		{name: "a session at the same time as the classification", run: sessionRace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h, s := newStore(t)
			tc.run(t, h, s)
		})
	}
}

// controlID is a person of the cases. Each write for this person passes, so a
// refusal for the external service principal has no other cause.
const (
	controlID      = "prn-control"
	controlSubject = "corp:control"
	pendingRow     = "pending-row"
)

func newSession(id, owner string) session.Session {
	return session.Session{
		CreatedAt: suiteTime(), LastSeenAt: suiteTime(), AuthTime: suiteTime(), EndedAt: time.Time{},
		ID: "ses-" + id, PrincipalID: owner, Provider: corpID, EndReason: "", SignInReason: "",
		SourceIP: sourceIP, UserAgent: userAgent, Generation: 0,
	}
}

func sessionEntry(s session.Session) audit.Entry { return entryFor("session:" + s.ID) }

func secretOf(id string) session.Digest { return sha256.Sum256([]byte("session " + id)) }

func deniedEntry(object string) audit.Entry {
	e := entryFor(object)
	e.Kind, e.Outcome = audit.KindSecurity, audit.OutcomeDenied

	return e
}

func addControl(t *testing.T, h Harness) {
	t.Helper()
	addAccount(t, h, controlID, controlSubject, "control")
}

// allowReach is the check of a caller that has the reach of every person.
func allowReach(context.Context, principal.GroupReads, []string, []string) error { return nil }

func addProvider(t *testing.T, s SignInRecords) {
	t.Helper()

	err := s.CreateProviderConfig(t.Context(), session.ProviderConfig{
		CreatedAt: suiteTime(), UpdatedAt: suiteTime(), ID: corpID, Mode: session.ModeOIDC,
		Issuer: "https://corp.idp.example", DisplayName: "Corp", ClientID: "dustpan", SealedSecret: []byte("sealed"),
		Scopes: nil, OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "", EmailClaim: "",
		}, Version: 1, AutoCreate: true, Enabled: true, Directory: nil, CASServerURL: "", CASSubjectAttribute: "", HeaderPreset: "", HeaderName: "", HeaderIssuer: "", HeaderAudience: "", HeaderKeyURL: "", HeaderSignerARN: "", HeaderClientID: "", HeaderTrustedProxies: nil, Unreadable: nil,
	}, entryFor("sign-in-provider:corp"), allowReach)
	if err != nil {
		t.Fatalf("create the provider: %v", err)
	}
}

func alertOf(s session.Session) notify.Notification {
	return notify.Notification{
		ID: notify.IDPrefix + s.ID, Type: notify.BreakGlassUsed, Scope: notify.ServerScope(),
		Object: notify.NotificationsObject(notify.ServerScope()), ObjectID: "", Subject: "", Agent: "",
		Severity: notify.SeverityCritical, Summary: "a break-glass account signed in", Links: nil, Attributes: nil,
		Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}}, DedupeKey: s.ID, At: suiteTime(),
		Sequence: 0,
	}
}

func sessionWrites(t *testing.T, h Harness, s SignInRecords) {
	t.Helper()
	addProvider(t, s)
	addClassified(t, h)
	addControl(t, h)

	used, err := s.GetProviderConfig(t.Context(), corpID)
	if err != nil {
		t.Fatalf("read the provider: %v", err)
	}

	for name, write := range map[string]func(ctx context.Context, ss session.Session) error{
		"plain": func(ctx context.Context, ss session.Session) error {
			_, err := s.CreateSession(ctx, ss, secretOf(ss.ID), sessionEntry(ss))
			return err
		},
		"alert": func(ctx context.Context, ss session.Session) error {
			_, err := s.CreateSessionWithAlert(ctx, ss, secretOf(ss.ID), sessionEntry(ss), alertOf(ss))
			return err
		},
		"provider": func(ctx context.Context, ss session.Session) error {
			_, err := s.CreateProviderSession(ctx, ss, &used, secretOf(ss.ID), sessionEntry(ss))
			return err
		},
	} {
		if err := write(t.Context(), newSession(name+"-control", controlID)); err != nil {
			t.Errorf("%s: session of a person = %v", name, err)
		}

		err := write(t.Context(), newSession(name, personID))
		wantError(t, name+": session of a service principal", err, session.ErrPrincipalNotFound)
	}

	wantCount(t, h, "live sessions", liveSessions+`'`+personID+`'`, 0)
}

func newPasskey(owner string) mfa.Passkey {
	return mfa.Passkey{
		CreatedAt: suiteTime(), LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-" + owner,
		PersonID: owner, Name: "key", CredentialID: []byte("credential-of-" + owner),
		PublicKey: mfatest.ValidPublicKey(), Transports: nil, AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
	}
}

func newPending(owner string) mfa.Pending {
	return mfa.Pending{
		CreatedAt: suiteTime(), ExpiresAt: suiteTime().Add(mfa.PendingLifetime), FirstAt: suiteTime(),
		ID: mfa.PendingIDPrefix + owner, PersonID: owner, Method: mfa.FirstLDAP, SourceIP: sourceIP,
		UserAgent: userAgent, Failures: 0, EnrollsOnly: false,
	}
}

func recoveryDigests() []mfa.Digest {
	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)
	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf([]byte("code "+strconv.Itoa(i))))
	}

	return ds
}

// factorWrites writes each factor of a person and of an external service
// principal.
func factorWrites(t *testing.T, h Harness, s SignInRecords) {
	t.Helper()
	addClassified(t, h)
	addControl(t, h)

	for name, tc := range map[string]struct {
		write func(ctx context.Context, owner string) error
		want  error
		count string
		// denial is the start of the object of the denied entry. The service writes
		// the entry of a passkey, so the store writes none.
		denial string
	}{
		"passkey": {
			write: func(ctx context.Context, owner string) error {
				_, err := s.AddPasskey(ctx, newPasskey(owner), 0, entryFor("passkey:pky-"+owner))
				return err
			},
			want: mfa.ErrInvalid, count: `SELECT COUNT(*) FROM passkeys WHERE principal_id = `, denial: "",
		},
		"one-time code": {
			write: func(ctx context.Context, owner string) error {
				var f stepup.TOTP

				f.ID, f.PersonID, f.Sealed = "tot-"+owner, owner, []byte{1, 2, 3}
				f.Pending, f.PendingUntil = true, suiteTime().Add(time.Minute)

				return s.EnrollTOTP(ctx, f, entryFor("totp:"+owner), deniedEntry("totp:"+owner))
			},
			want: stepup.ErrInvalid, count: `SELECT COUNT(*) FROM mfa_totp_factors WHERE person_id = `,
			denial: "totp:",
		},
		"recovery codes": {
			write: func(ctx context.Context, owner string) error {
				return s.ReplaceRecoveryCodes(
					ctx, owner, recoveryDigests(), entryFor("recovery:"+owner), deniedEntry("recovery:"+owner),
				)
			},
			want: mfa.ErrInvalid, count: "", denial: "recovery:",
		},
		"pending second factor": {
			write: func(ctx context.Context, owner string) error {
				return s.CreatePending(ctx, newPending(owner), mfa.DigestOf([]byte(owner)), deniedEntry("pending:"+owner))
			},
			want: mfa.ErrInvalid, count: "", denial: "pending:",
		},
	} {
		if err := tc.write(t.Context(), controlID); err != nil {
			t.Errorf("%s of a person = %v", name, err)
		}

		wantError(t, name+" of a service principal", tc.write(t.Context(), personID), tc.want)

		if tc.denial != "" {
			if e := lastEntry(t, h, tc.denial+personID); e.Outcome != audit.OutcomeDenied {
				t.Errorf("%s: entry = %+v, want a denial", name, e)
			}
		}

		if tc.count != "" {
			wantCount(t, h, name, tc.count+`'`+personID+`'`, 0)
		}
	}
}

// pendingBefore classifies a person who gave the first factor, and then sends
// the second factor.
func pendingBefore(t *testing.T, h Harness, s SignInRecords) {
	t.Helper()
	addAccount(t, h, personID, personSubject, alice)
	addRule(t, h, svcGlob)

	d := mfa.DigestOf([]byte(pendingRow))
	if err := s.CreatePending(t.Context(), newPending(personID), d, deniedEntry("pending:row")); err != nil {
		t.Fatalf("pending second factor of a person: %v", err)
	}

	signIn(t, h, personSubject, svcName)

	ss := newSession(pendingRow, personID)

	c, err := mfa.NewCompletion(ss, secretOf(ss.ID), sessionEntry(ss))
	if err != nil {
		t.Fatalf("completion: %v", err)
	}

	_, err = s.CompletePending(t.Context(), d, suiteTime(), &c, deniedEntry("pending:row"))
	wantError(t, "the late second factor", err, mfa.ErrInvalid)

	if e := lastEntry(t, h, "pending:row"); e.Outcome != audit.OutcomeDenied {
		t.Errorf("entry = %+v, want a denial", e)
	}

	wantCount(t, h, "live sessions", liveSessions+`'`+personID+`'`, 0)
}

// breakGlassMark sends the only write of a break-glass mark, with the ID of an
// external service principal and with its kind.
func breakGlassMark(t *testing.T, h Harness, s SignInRecords) {
	t.Helper()
	addClassified(t, h)

	stored := person(personID, "break-glass:stored")
	stored.BreakGlass, stored.Source = true, principal.SourceLocal

	service := person("prn-glass", "break-glass:service")
	service.BreakGlass, service.Source, service.Kind = true, principal.SourceLocal, principal.KindService

	for name, p := range map[string]*principal.Principal{"the stored ID": &stored, "the kind": &service} {
		e := entryFor(principal.Ref(p.ID))
		e.Changes = []audit.Change{{Key: "passkey", Old: nil, New: "pky-" + p.ID, Layer: "", TakesEffect: ""}}

		if err := s.AddBreakGlassPerson(t.Context(), *p, newPasskey(p.ID), e); err == nil {
			t.Errorf("%s: the store gave a service principal the break-glass mark", name)
		}
	}

	wantKind(t, h, personID, principal.KindService)

	if f := getExternal(t, h, personID); f.Record.BreakGlass || f.Record.Subject != personSubject {
		t.Errorf("principal = %+v, want no change", f.Record)
	}

	wantCount(t, h, "marked service principals",
		`SELECT COUNT(*) FROM principals WHERE break_glass = (1 = 1) AND kind = 'service'`, 0)
}

// sessionRace starts a session and classifies its person at the same time. In
// each order, no session lives after both.
func sessionRace(t *testing.T, h Harness, s SignInRecords) {
	t.Helper()
	addRule(t, h, svcGlob)

	for i := range 10 {
		n := strconv.Itoa(i)
		id, subject := "prn-race"+n, "corp:race"+n
		addAccount(t, h, id, subject, "race"+n)

		var (
			wg                   sync.WaitGroup
			sessionErr, classErr error
		)

		wg.Go(func() {
			ss := newSession("race"+n, id)
			_, sessionErr = s.CreateSession(t.Context(), ss, secretOf(ss.ID), sessionEntry(ss))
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

		if sessionErr != nil && !errors.Is(sessionErr, session.ErrPrincipalNotFound) {
			t.Errorf("session = %v, want ErrPrincipalNotFound", sessionErr)
		}

		wantKind(t, h, id, principal.KindService)
		wantCount(t, h, "live sessions", liveSessions+`'`+id+`'`, 0)
	}
}
