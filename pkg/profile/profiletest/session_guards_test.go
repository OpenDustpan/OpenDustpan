package profiletest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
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
	svc.EndDeniedSession(ctx, openActor("admin"), fx.ns, opened.SessionID)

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

	fx.svc.EndDeniedSession(t.Context(), nil, fx.ns, opened.SessionID)
	fx.svc.EndDeniedSession(t.Context(), openActor(""), fx.ns, opened.SessionID)
	fx.svc.EndDeniedSession(t.Context(), openActor("other"), fx.ns, opened.SessionID)
	fx.svc.EndDeniedSession(t.Context(), openActor("admin"), fx.ns, "pos-../x")

	if err := readIt(); err != nil {
		t.Fatalf("read after the calls of others: %v", err)
	}

	fx.svc.EndDeniedSession(t.Context(), openActor("admin"), fx.ns, opened.SessionID)

	if err := readIt(); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("read after the end = %v, want ErrNotFound", err)
	}
}
