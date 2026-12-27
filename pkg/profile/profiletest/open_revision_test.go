package profiletest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

// newPinFixture returns a fixture whose profile base has two revisions: the first
// one with the region old and the tag stable, and the second one with the region
// new.
func newPinFixture(t *testing.T) openFixture {
	t.Helper()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "base", "schemaVersion: 1\nvalues:\n  region: old\n")

	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName("base")}
	if _, _, err := fx.svc.SetTag(t.Context(), openActor("admin"), target, "stable", 1); err != nil {
		t.Fatalf("tag base: %v", err)
	}

	if _, err := saveAs(t, fx, "admin", "base", "schemaVersion: 1\nvalues:\n  region: new\n"); err != nil {
		t.Fatalf("save base: %v", err)
	}

	return fx
}

// TestOpenReadsTheRevisionOfAnImport opens an import with a tag, with a number and
// with no revision, and reads the names of the audit entry.
func TestOpenReadsTheRevisionOfAnImport(t *testing.T) {
	t.Parallel()

	for ref, want := range map[string]struct{ region, read string }{
		"base@stable": {"old", "base@1"},
		"base@1":      {"old", "base@1"},
		"base":        {"new", "base@2"},
	} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()

			fx := newPinFixture(t)
			createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [\""+ref+"\"]\n")

			_, data := openRef(t, fx)
			if data.Values["region"] != want.region {
				t.Errorf("region = %v, want %s", data.Values["region"], want.region)
			}

			wantOpenEntry(t, fx, want.read)
		})
	}
}

// wantOpenEntry checks the one access entry of an open of root with no paths: the
// consumer, the paths, and the revisions root@1 and read.
func wantOpenEntry(t *testing.T, fx openFixture, read string) {
	t.Helper()

	entries := accessEntries(fx, fx.ns)
	if len(entries) != 1 {
		t.Fatalf("access entries = %d, want 1", len(entries))
	}

	got := map[string]any{}
	for _, c := range entries[0].Changes {
		got[c.Key] = c.New
	}

	names, ok := got["profiles"].(string)
	if !ok || !slices.Contains(strings.Split(names, ","), read) ||
		!slices.Contains(strings.Split(names, ","), "root@1") {
		t.Errorf("profiles of the entry = %v, want root@1 and %s", got["profiles"], read)
	}

	if got["consumer"] != "api" || got["paths"] != "all" {
		t.Errorf("entry = %v, want the consumer api and all paths", got)
	}
}

// TestOpenRefusesARetractedPin opens a profile whose import names a revision that
// was retracted after the save.
func TestOpenRefusesARetractedPin(t *testing.T) {
	t.Parallel()

	fx := newPinFixture(t)
	createOpenProfile(t, fx, "root", "schemaVersion: 1\nimports: [\"base@1\"]\n")

	by := openActor("admin")
	by.By.Reason = "a secret in a plain value"

	target := profile.Target{Namespace: fx.ns, Ref: profile.RefByName("base")}
	if _, _, err := fx.svc.Retract(t.Context(), by, target, 1, 2); err != nil {
		t.Fatalf("retract base@1: %v", err)
	}

	_, err := openRoot(t, fx)
	if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), "revision 1 of base is retracted") {
		t.Errorf("open error = %v, want ErrInvalid that names the revision and the profile", err)
	}

	wantNoSession(t, fx)
}

// TestOpenOfAnUnknownProfileWithNoGrant must not tell a caller with no access that
// no profile has the name.
func TestOpenOfAnUnknownProfileWithNoGrant(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)

	_, err := openAs(t, fx, "nobody", openSpec{
		ref: profile.RefByName("absent"), paths: nil, consumer: profile.OpenConsumerAPI, duration: 0,
	})
	if !errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrNotFound) {
		t.Errorf("open error = %v, want only ErrDenied", err)
	}
}

// TestOpenStoresOnlySealedText reads the stored session: the service must give the
// store the output of the sealer, for the scope of the root profile.
func TestOpenStoresOnlySealedText(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	createOpenProfile(t, fx, "root", docWithSecret())

	var given []byte

	fx.svc = rebuildOpenService(t, fx, func(cfg *profile.Config) {
		cfg.Sealer = markedSealer{Sealer: cfg.Sealer, last: &given}
	})

	opened, err := openRoot(t, fx)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	sess := fx.m.sessions[fx.ns][opened.SessionID]
	if sess == nil {
		t.Fatalf("no session %s in the store", opened.SessionID)
	}

	if len(given) == 0 || !bytes.Equal(sess.Sealed(), given) {
		t.Errorf("stored text = %q, want the output of the sealer %q", sess.Sealed(), given)
	}
}

// TestReadSessionThatEnded reads a session of the caller after its end. A caller
// with no access to the namespace gets the denial: the answer must not tell it
// that the session ended.
func TestReadSessionThatEnded(t *testing.T) {
	t.Parallel()

	fx := newOpenFixture(t)
	root := createOpenProfile(t, fx, "root", docWithSecret())
	fx.grants[objectKey(t, fx, root)] = []identity.Action{open}

	for subject, want := range map[string]error{"admin": profile.ErrNotFound, "ci": identity.ErrDenied} {
		id := putEndedSession(t, fx, root, subject)

		_, err := fx.svc.ReadSession(t.Context(), openActor(subject), fx.ns, id, nil)
		if !errors.Is(err, want) {
			t.Errorf("%s reads an ended session: %v, want %v", subject, err, want)
		}
	}
}

// putEndedSession stores a session of subject that ended one hour ago, and returns
// its ID.
func putEndedSession(t *testing.T, fx openFixture, root profile.Profile, subject string) string {
	t.Helper()

	sess, err := profile.NewSession(profile.SessionParams{
		ID: profile.NewSessionID(), Namespace: fx.ns, Root: root.ID,
		Owner: profile.PrincipalOwner(subject), Consumer: profile.OpenConsumerAPI, Paths: nil,
		Sealed: []byte("sealed"), CreatedAt: openNow().Add(-2 * time.Hour), ExpiresAt: openNow().Add(-time.Hour),
	})
	if err != nil {
		t.Fatalf("make session: %v", err)
	}

	var full namespace.Namespace

	if full, err = (memNamespaces{m: fx.m}).GetNamespace(t.Context(), fx.ns); err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	entries := []audit.Entry{openStoreEntry(fx.ns)}
	if err = (memSessions{m: fx.m}).Put(t.Context(), sess, full.Fence(), entries); err != nil {
		t.Fatalf("put session: %v", err)
	}

	return sess.ID()
}

// wantNoSession checks that the store holds no session.
func wantNoSession(t *testing.T, fx openFixture) {
	t.Helper()

	if n := len(fx.m.sessions[fx.ns]); n != 0 {
		t.Errorf("sessions = %d, want 0", n)
	}
}

// markedSealer keeps the last text that it sealed.
type markedSealer struct {
	profile.Sealer

	last *[]byte
}

// Encrypt implements profile.Sealer.
func (s markedSealer) Encrypt(ctx context.Context, sc secret.Scope, in [][]byte) ([][]byte, error) {
	out, err := s.Sealer.Encrypt(ctx, sc, in)
	if err != nil {
		return nil, fmt.Errorf("marked sealer: %w", err)
	}

	if len(out) == 1 {
		*s.last = out[0]
	}

	return out, nil
}
