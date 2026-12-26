package workspace_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// capabilityCheck is one of the two read-only capability checks.
type capabilityCheck func(
	svc *workspace.Service, id workspace.StateVersionID, tok token.Token,
) (namespace.Name, error)

// checker binds a check to its test and fixture.
type checker struct {
	t     *testing.T
	f     fixture
	check capabilityCheck
}

// readVersion returns the stored version row, or the zero version when the
// row does not exist.
func (c checker) readVersion(label string, id workspace.StateVersionID) workspace.StateVersion {
	c.t.Helper()

	v, err := c.f.store.GetStateVersion(c.t.Context(), id)
	if err != nil && !errors.Is(err, workspace.ErrStateVersionNotFound) {
		c.t.Fatalf("%s: read version: %v", label, err)
	}

	return v
}

// checkOutcome proves got matches want, and a success also returns the
// namespace of the workspace.
func (c checker) checkOutcome(
	label string, ns namespace.Name, got, want error,
) {
	c.t.Helper()

	mismatch := want == nil && got != nil || want != nil && !errors.Is(got, want)
	if mismatch {
		c.t.Errorf("%s: err = %v, want %v", label, got, want)
	}

	if want == nil && got == nil && ns != "acme" {
		c.t.Errorf("%s: namespace = %q, want acme", label, ns)
	}
}

// expect runs check and proves three things: it returns want (nil, or a
// sentinel that errors.Is matches), a success also returns the namespace of
// the workspace, and the version row reads back identical before and after,
// so the check wrote nothing.
func (c checker) expect(label string, id workspace.StateVersionID, tok token.Token, want error) {
	c.t.Helper()

	before := c.readVersion(label, id)
	ns, got := c.check(c.f.svc, id, tok)
	after := c.readVersion(label, id)

	if !reflect.DeepEqual(before, after) {
		c.t.Fatalf("%s: version row changed by the check: before %+v, after %+v", label, before, after)
	}

	c.checkOutcome(label, ns, got, want)
}

// beginVersion locks nothing new: it begins a pending state version.
func beginVersion(t *testing.T, f fixture, serial int64) workspace.PendingState {
	t.Helper()

	pending, err := f.svc.BeginState(
		t.Context(),
		f.ws.ID,
		"alice",
		newState("l1", serial, "{\"v\":1}"),
		authority(forcedOnly(), nil),
	)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	return pending
}

// runCapabilityChecks drives the table of ADR 45 for one check.
// finalizedExpired is what the check answers for a finalized version whose
// capability window has passed.
func runCapabilityChecks(t *testing.T, check capabilityCheck, finalizedExpired error) {
	t.Helper()

	f := newFixture(t)
	ctx := t.Context()

	if _, err := f.svc.Lock(ctx, f.ws.ID, "alice", "apply"); err != nil {
		t.Fatalf("lock: %v", err)
	}

	c := checker{t: t, f: f, check: check}
	pending := beginVersion(t, f, 1)
	id := pending.Version.ID

	other, err := token.New()
	if err != nil {
		t.Fatalf("token: %v", err)
	}

	c.expect("valid pending capability", id, pending.Upload, nil)
	c.expect("wrong capability", id, other, workspace.ErrUploadDenied)
	c.expect("unknown version", "sv-missing", pending.Upload, workspace.ErrStateVersionNotFound)

	body := strings.NewReader("{\"v\":1}")
	if _, uploadErr := f.svc.Upload(ctx, id, pending.Upload, body); uploadErr != nil {
		t.Fatalf("upload: %v", uploadErr)
	}

	c.expect("finalizing capability again", id, pending.Upload, nil)
	c.expect("other capability after finalize", id, other, workspace.ErrUploadDenied)

	late := beginVersion(t, f, 2)

	*f.now = f.now.Add(workspace.UploadWindow)

	c.expect("expired capability", late.Version.ID, late.Upload, workspace.ErrUploadDenied)

	if finalizedExpired == nil {
		c.expect("expired capability on a finalized version", id, pending.Upload, nil)

		return
	}

	c.expect("expired capability on a finalized version", id, pending.Upload, finalizedExpired)
}

// TestCheckUpload proves the capability check reports what Upload enforces
// without reading any body and without writing anything.
func TestCheckUpload(t *testing.T) {
	t.Parallel()

	runCapabilityChecks(t, func(
		svc *workspace.Service, id workspace.StateVersionID, tok token.Token,
	) (namespace.Name, error) {
		owner, err := svc.CheckUpload(t.Context(), id, tok)

		return owner.Namespace, err
	}, nil)
}

// TestCheckJSONRenderingUpload does the same for the JSON rendering upload,
// where an expired capability fails even on a finalized version.
func TestCheckJSONRenderingUpload(t *testing.T) {
	t.Parallel()

	runCapabilityChecks(t, func(
		svc *workspace.Service, id workspace.StateVersionID, tok token.Token,
	) (namespace.Name, error) {
		owner, err := svc.CheckJSONRenderingUpload(t.Context(), id, tok)

		return owner.Namespace, err
	}, workspace.ErrUploadDenied)
}
