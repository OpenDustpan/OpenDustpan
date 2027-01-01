package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// TestSessionReadChecksEachImport opens a session of a profile with an import
// and then ends the grant on the import only. The next read is a denial and
// deletes the session, so a new grant does not bring it back.
func TestSessionReadChecksEachImport(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	base := createOpenProfile(t, fx, "base", docWithSecret())
	root := createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [base]\nvalues:\n  x: 1\n")

	for _, p := range []profile.Profile{base, root} {
		fx.grants[objectKey(t, fx, p)] = []identity.Action{open}
	}

	opened, err := openAs(t, fx, "ci", openSpec{
		ref: profile.RefByName("root"), paths: nil, consumer: profile.OpenConsumerAPI, duration: 0,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	readIt := func() error {
		_, readErr := fx.svc.ReadSession(t.Context(), openActor("ci"), fx.ns, opened.SessionID, nil)

		return readErr
	}

	if err := readIt(); err != nil {
		t.Fatalf("read with both grants: %v", err)
	}

	delete(fx.grants, objectKey(t, fx, base))

	if err := readIt(); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("read after the grant on the import ended = %v, want a denial", err)
	}

	fx.grants["ci"] = []identity.Action{open}

	if err := readIt(); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("read after a new grant = %v, want ErrNotFound: the denial deletes the session", err)
	}
}

// objectKey returns the key of a grant to ci on the object of p.
func objectKey(t *testing.T, fx openFixture, p profile.Profile) string {
	t.Helper()

	obj, err := profile.ObjectOf(fx.ns, p.ID)
	if err != nil {
		t.Fatalf("object of %s: %v", p.Name, err)
	}

	return "ci " + obj.String()
}

// TestDeniedReadEndsTheSessionOfADeletedProfile denies a read after the delete
// of the root profile. The session must end, so a new grant does not bring the
// values back.
func TestDeniedReadEndsTheSessionOfADeletedProfile(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	root := createOpenProfile(t, fx, "root", docWithSecret())
	key := objectKey(t, fx, root)
	fx.grants[key] = []identity.Action{open}

	opened, err := openAs(t, fx, "ci", openSpec{
		ref: profile.RefByName("root"), paths: nil, consumer: profile.OpenConsumerAPI, duration: 0,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	err = fx.svc.Delete(t.Context(), openActor("admin"),
		profile.Target{Namespace: fx.ns, Ref: profile.RefByID(root.ID)}, profile.Removal{IfLatest: 0, Reason: ""})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}

	readIt := func() error {
		_, readErr := fx.svc.ReadSession(t.Context(), openActor("ci"), fx.ns, opened.SessionID, nil)

		return readErr
	}

	delete(fx.grants, key)

	if err := readIt(); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("read after the grant ended = %v, want a denial", err)
	}

	fx.grants["ci"] = []identity.Action{open}

	if err := readIt(); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("read after a new grant = %v, want ErrNotFound", err)
	}
}

// canceledDelete refuses the delete of a session when its context ended, as a
// database does.
type canceledDelete struct{ profile.Sessions }

func (s canceledDelete) Delete(
	ctx context.Context, id string, owner profile.SessionOwner, fence namespace.Fence, entries []audit.Entry,
) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("delete: %w", err)
	}

	return s.Sessions.Delete(ctx, id, owner, fence, entries)
}

// mustEnd ends the session id of the caller a. No step may have a fault.
func mustEnd(ctx context.Context, t *testing.T, svc *profile.Service, a *profile.Actor, id string) {
	t.Helper()

	if err := svc.EndDeniedSession(ctx, a, "acme", id); err != nil {
		t.Errorf("end the session: %v", err)
	}
}

// TestEndDeniedSessionAfterADisconnect ends a session for a client that
// closed its connection. The session must still end.
func TestEndDeniedSessionAfterADisconnect(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", docWithSecret())
	svc := rebuildOpenService(t, fx, func(c *profile.Config) { c.Sessions = canceledDelete{Sessions: c.Sessions} })

	opened, err := openRoot(t, fx)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	mustEnd(ctx, t, svc, openActor("admin"), opened.SessionID)

	_, err = svc.ReadSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID, nil)
	if !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("read after the end = %v, want ErrNotFound", err)
	}
}

// faultGet fails each read of a session with a fault of the store.
type faultGet struct{ profile.Sessions }

var errGetFault = errors.New("the database does not answer")

func (faultGet) Get(
	context.Context, namespace.Name, string, profile.SessionOwner, time.Time,
) (profile.Session, error) {
	return profile.Session{}, errGetFault
}

// TestStoreFaultIsNoDenial reads a session while the store fails, as a caller
// whose grant is on the profile only. The answer is the fault, not a denial:
// a denial would end a session that the caller may still read.
func TestStoreFaultIsNoDenial(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	root := createOpenProfile(t, fx, "root", docWithSecret())
	fx.grants[objectKey(t, fx, root)] = []identity.Action{open}

	opened, err := openAs(t, fx, "ci", openSpec{
		ref: profile.RefByName("root"), paths: nil, consumer: profile.OpenConsumerAPI, duration: 0,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	svc := rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Sessions = faultGet{Sessions: memSessions{m: fx.m}}
	})

	_, err = svc.ReadSession(t.Context(), openActor("ci"), fx.ns, opened.SessionID, nil)
	if !errors.Is(err, errGetFault) || errors.Is(err, identity.ErrDenied) {
		t.Errorf("read = %v, want the fault of the store", err)
	}

	_, err = svc.SessionObject(t.Context(), openActor("ci").Principal, fx.ns, opened.SessionID)
	if !errors.Is(err, errGetFault) {
		t.Errorf("session object = %v, want the fault of the store", err)
	}
}

// payloadSealer answers plain for each decrypt, as if the stored answer came
// from another version or a changed row.
type payloadSealer struct {
	profile.Sealer

	plain string
}

func (s payloadSealer) Decrypt(context.Context, secret.Scope, [][]byte) ([][]byte, error) {
	return [][]byte{[]byte(s.plain)}, nil
}

// TestSessionReadNeedsTheRootInItsProfiles reads a session whose stored answer
// does not name the profiles that the open read. The read must fail: the server
// cannot check the grants on profiles that the answer does not name.
func TestSessionReadNeedsTheRootInItsProfiles(t *testing.T) {
	t.Parallel()

	const values = `{"values":{"x":{"value":"hunter2"}}`

	for name, plain := range map[string]string{
		"no profiles":     values + `}`,
		"null":            values + `,"profiles":null}`,
		"an empty list":   values + `,"profiles":[]}`,
		"another profile": values + `,"profiles":["prf-other"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "root", docWithSecret())
			opened, err := openRoot(t, fx)
			if err != nil {
				t.Fatalf("open: %v", err)
			}

			svc := rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Sealer = payloadSealer{Sealer: c.Sealer, plain: plain}
			})

			data, err := svc.ReadSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID, nil)
			if !errors.Is(err, profile.ErrInvalid) || len(data.Values) != 0 {
				t.Errorf("read = %v, %v, want ErrInvalid and no value", data, err)
			}
		})
	}
}

// brokenEnd answers readErr and deleteErr at the end of a session, and counts
// the reads.
type brokenEnd struct {
	profile.Sessions

	gets               *int
	readErr, deleteErr error
}

func (s brokenEnd) Get(
	ctx context.Context, ns namespace.Name, id string, owner profile.SessionOwner, now time.Time,
) (profile.Session, error) {
	*s.gets++

	if s.readErr != nil {
		return profile.Session{}, s.readErr
	}

	return s.Sessions.Get(ctx, ns, id, owner, now)
}

func (s brokenEnd) Delete(
	context.Context, string, profile.SessionOwner, namespace.Fence, []audit.Entry,
) error {
	return s.deleteErr
}

// faultNamespaces fails each read of a namespace.
type faultNamespaces struct{ namespace.Store }

func (faultNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, errGetFault
}

// TestEndDeniedSessionReportsAFailure fails each step of the end of a session
// after a denial. The log names the step and never the fault, and the entry
// says what happened to the session. A denial with no entry answers the fault.
func TestEndDeniedSessionReportsAFailure(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		readErr, deleteErr error
		noNamespace        bool
		step, reason       string
		// want is the fault that leaves the denial with no entry.
		want error
	}{
		"the read fails": {
			readErr: errGetFault, deleteErr: nil, noNamespace: false, step: "read the session", reason: "", want: errGetFault,
		},
		"the session is gone before the read": {
			readErr: profile.ErrNotFound, deleteErr: nil, noNamespace: false, step: "", reason: "",
			want: nil,
		},
		"the namespace read fails": {
			readErr: nil, deleteErr: nil, noNamespace: true, step: "read the namespace", reason: "",
			want: errGetFault,
		},
		"the delete fails": {
			readErr: nil, deleteErr: errGetFault, noNamespace: false, step: "delete the session",
			reason: "the server could not delete the open session after a denied read",
			want:   nil,
		},
		"another read deleted the session": {
			readErr: nil, deleteErr: profile.ErrNotFound, noNamespace: false, step: "",
			reason: "the open session ended before the denied read could delete it",
			want:   nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fx := newOpenFixture(t)
			createOpenProfile(t, fx, "root", docWithSecret())

			opened, err := openRoot(t, fx)
			if err != nil {
				t.Fatalf("open: %v", err)
			}

			var lost atomic.Int64
			var logs strings.Builder

			svc := rebuildOpenService(t, fx, func(c *profile.Config) {
				c.Sessions = brokenEnd{
					Sessions: c.Sessions, gets: new(int), readErr: tc.readErr, deleteErr: tc.deleteErr,
				}
				c.Logger = slog.New(slog.NewTextHandler(&logs, nil))

				if tc.noNamespace {
					c.Namespaces = faultNamespaces{Store: c.Namespaces}
				}
			}, profile.WithLostRefusalCount(func() { lost.Add(1) }))

			before := len(fx.m.entries[fx.ns])
			err = svc.EndDeniedSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID)
			checkEndLog(t, logs.String(), tc.step)

			checkEndFault(t, err, tc.want, logs.String())

			wantLost := int64(0)
			if tc.want != nil {
				wantLost = 1
			}
			if got := lost.Load(); got != wantLost {
				t.Errorf("lost refusals = %d, want %d", got, wantLost)
			}

			checkReasons(t, entriesAfter(fx.m.entries[fx.ns], before), tc.reason)
		})
	}
}

// checkEndFault checks the answer err of the end of a session. A step that leaves the
// denial with no entry is the answer, and the log then holds the warning.
func checkEndFault(t *testing.T, err, want error, log string) {
	t.Helper()

	if want == nil {
		if err != nil {
			t.Errorf("error = %v, want none", err)
		}

		return
	}

	if !errors.Is(err, want) {
		t.Errorf("error = %v, want %v", err, want)
	}

	checkWarning(t, log)
}

// checkEndLog checks that text names step and no detail, or that it is empty
// when step is empty.
func checkEndLog(t *testing.T, text, step string) {
	t.Helper()

	if (step == "") != (text == "") || !strings.Contains(text, step) {
		t.Errorf("log = %q, want the step %q", text, step)
	}

	for _, detail := range []string{errGetFault.Error(), openSecret} {
		if strings.Contains(text, detail) {
			t.Errorf("log = %q holds %q", text, detail)
		}
	}
}

// entriesAfter returns the entries that follow the first n.
func entriesAfter(entries []audit.Entry, n int) []audit.Entry {
	if entries == nil || len(entries) < n {
		return nil
	}

	return entries[n:]
}

// checkReasons checks that entries hold one denied entry with reason, or none
// when reason is empty.
func checkReasons(t *testing.T, entries []audit.Entry, reason string) {
	t.Helper()

	if reason == "" {
		if len(entries) != 0 {
			t.Errorf("entries = %+v, want none", entries)
		}

		return
	}

	if len(entries) != 1 || entries[0].Reason != reason || entries[0].Outcome != audit.OutcomeDenied {
		t.Errorf("entries = %+v, want one denied entry with the reason %q", entries, reason)
	}
}

// TestEndDeniedSessionRefusesHostileInput sends a caller with no subject and
// hostile IDs. None of them reaches the store.
func TestEndDeniedSessionRefusesHostileInput(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	gets := 0
	svc := rebuildOpenService(t, fx, func(c *profile.Config) {
		c.Sessions = brokenEnd{Sessions: c.Sessions, gets: &gets, readErr: nil, deleteErr: nil}
	})

	mustEnd(t.Context(), t, svc, nil, profile.NewSessionID())
	mustEnd(t.Context(), t, svc, openActor(""), profile.NewSessionID())

	for _, id := range []string{"", "pos-../x", "pos-a\r\nb", "' OR 1=1 --", strings.Repeat("a", 5000)} {
		mustEnd(t.Context(), t, svc, openActor("admin"), id)
	}

	if gets != 0 {
		t.Errorf("%d reads reached the store, want none", gets)
	}
}

// TestEndDeniedSession ends only a session of the caller.
func TestEndDeniedSession(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", docWithSecret())
	fx.grants["other"] = []identity.Action{open}

	opened, err := openRoot(t, fx)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	readIt := func() error {
		_, readErr := fx.svc.ReadSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID, nil)

		return readErr
	}

	mustEnd(t.Context(), t, fx.svc, nil, opened.SessionID)
	mustEnd(t.Context(), t, fx.svc, openActor(""), opened.SessionID)
	mustEnd(t.Context(), t, fx.svc, openActor("other"), opened.SessionID)
	mustEnd(t.Context(), t, fx.svc, openActor("admin"), "pos-../x")

	if err := readIt(); err != nil {
		t.Fatalf("read after the calls of others: %v", err)
	}

	before := len(fx.m.entries[fx.ns])
	mustEnd(t.Context(), t, fx.svc, openActor("admin"), opened.SessionID)
	checkReasons(t, entriesAfter(fx.m.entries[fx.ns], before),
		"the server deletes the open session after a denied read")

	if err := readIt(); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("read after the end = %v, want ErrNotFound", err)
	}
}
