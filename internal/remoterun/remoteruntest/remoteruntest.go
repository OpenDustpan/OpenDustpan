// Package remoteruntest is the conformance suite of remoterun.Store, and an
// implementation in memory.
package remoteruntest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/remoterun"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// Backend is what a conformance run of the remote runs needs from an
// adapter: the port, the read of the audit entries, and the writes that seed a
// namespace and a workspace.
type Backend interface {
	remoterun.Store
	// List reads the audit entries of a namespace.
	List(ctx context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error)
	CreateNamespace(ctx context.Context, ns namespace.Namespace) error
	CreateWorkspace(ctx context.Context, w workspace.Workspace, fence namespace.Fence) error
	// DeleteWorkspace soft-deletes the workspace of ref.
	DeleteWorkspace(
		ctx context.Context, ref workspace.Ref, guard workspace.DeleteGuard, fence namespace.Fence,
		d inventory.Deletion,
	) error
	// CreateJob stores a new job.
	CreateJob(ctx context.Context, j *job.Job, fence namespace.Fence) error
}

// BackendFactory returns an empty backend.
type BackendFactory func(t *testing.T) Backend

const (
	runConfig  = remoterun.ConfigVersionID("cv-0123456789abcdefghij")
	runConfig2 = remoterun.ConfigVersionID("cv-other6789abcdefghij")
	runID      = remoterun.ID("run-0123456789abcdefghij")
	runParts   = 8

	principal = "ada"
	network   = workspace.Name("network")
	reason    = "because"
	nul       = "a\x00b"
	noID      = "no ID"
	noTime    = "no time"
	badTime   = "time with a part of a millisecond"
	epoch     = "time 0"
	badBy     = "NUL in the creator"
	longBy    = "long creator"
)

// runWorld is a backend with two namespaces of two workspaces each.
type runWorld struct {
	Backend

	acme, other              namespace.Fence
	wsAcme, wsAcme2, wsOther workspace.ID
	capability               token.Token
}

// RunStore runs the conformance suite of remoterun.Store
// against the backends that newBackend returns. Each adapter runs it. The
// hostile cases send their input straight to the store, as if the service and
// the HTTP handler did no check.
func RunStore(t *testing.T, newBackend BackendFactory) {
	t.Helper()

	cases := []struct {
		name string
		run  func(t *testing.T, w *runWorld)
	}{
		{"configuration version round trip", runConfigRoundTrip},
		{"hostile configuration versions", runConfigHostile},
		{"configuration version with an ID in use", runConfigExists},
		{"IDs that are not valid", runInvalidIDs},
		{"configuration version of another namespace", runConfigOtherNamespace},
		{"limit of the versions that wait", runConfigLimit},
		{"TestUploadTokenOnce", runUploadTokenOnce},
		{"TestUploadGuess", runUploadGuess},
		{"TestUploadTokenExpired", runUploadTokenExpired},
		{"refused upload", runUploadRefused},
		{"hostile uploads", runUploadHostile},
		{"parallel uploads", runUploadParallel},
		{"parallel uploads of the same bytes", runUploadParallelSame},
		{"run round trip", runRoundTrip},
		{"hostile runs", runHostile},
		{"run and version of two workspaces", runOtherWorkspace},
		{"run of a version with no accepted upload", runNotReady},
		{"list the runs of a workspace", runList},
		{"end of a run", runEnd},
		{"hostile ends", runEndHostile},
		{"parallel ends", runEndParallel},
		{"end of a run that has a job", runEndWithJob},
		{"stale fence", runStaleFence},
		{"soft-deleted workspace", runDeletedWorkspace},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			c.run(t, newRunWorld(t, newBackend(t)))
		})
	}
}

// now returns the fixed time of the suite.
func now() time.Time { return time.UnixMilli(1_700_000_000_000).UTC() }

// entry returns a valid audit entry of the namespace of the fence.
func entry(fence namespace.Fence) audit.Entry {
	return audit.Entry{
		At: now(), Namespace: fence.Namespace, Subject: principal, IDPSubject: "", TokenID: "",
		Action: string(identity.ActionUnitClaimRegister), Object: "unit:network", Version: "", ValuePath: "",
		ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI,
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "",
		Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "", Origin: nil,
	}
}

func newRunWorld(t *testing.T, b Backend) *runWorld {
	t.Helper()

	acme, wsAcme := seedRunNamespace(t, b, "acme", "ws-acme")
	other, wsOther := seedRunNamespace(t, b, "other", "ws-other")

	capability, err := token.New()
	if err != nil {
		t.Fatalf("new token: %v", err)
	}

	return &runWorld{
		Backend: b, acme: acme, other: other,
		wsAcme: wsAcme, wsAcme2: wsAcme + "-2", wsOther: wsOther, capability: capability,
	}
}

func seedRunNamespace(
	t *testing.T, b Backend, name string, ws workspace.ID,
) (namespace.Fence, workspace.ID) {
	t.Helper()

	ns := namespace.Namespace{
		CreatedAt:           now(),
		ID:                  namespace.NewID(),
		Name:                namespace.Name(name),
		PrimaryInstallation: "local",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     1,
	}

	if err := b.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatalf("create namespace %s: %v", name, err)
	}

	for suffix, wsName := range map[workspace.ID]workspace.Name{"": network, "-2": "network-2"} {
		w := workspace.Workspace{
			NamespaceID: ns.ID, CreatedAt: now(), UpdatedAt: now(), LastRelease: workspace.NoRelease(),
			Lock:         workspace.Lock{TokenID: "", JobID: "", LockedAt: time.Time{}, ID: "", Holder: "", Reason: ""},
			InCollection: false, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
			Origin: identity.StateOrigin{Job: "", Commit: ""},
			ID:     ws + suffix, Ref: workspace.Ref{Namespace: ns.Name, Name: wsName}, Revision: 1,
		}
		if err := b.CreateWorkspace(t.Context(), w, ns.Fence()); err != nil {
			t.Fatalf("create workspace %s: %v", w.ID, err)
		}
	}

	return ns.Fence(), ws
}

// config returns a valid new configuration version of the first workspace.
func (w *runWorld) config(id remoterun.ConfigVersionID) remoterun.ConfigVersion {
	return remoterun.ConfigVersion{
		CreatedAt: now(), UploadExpiresAt: now().Add(remoterun.UploadWindow),
		UploadedAt: time.Time{}, Upload: w.capability.Digest(), BodyMAC: remoterun.BodyMAC{},
		ID: id, Workspace: w.wsAcme, CreatedBy: principal, Status: remoterun.ConfigPending,
		FileSet: "", Reason: "", Speculative: true,
	}
}

// upload returns an accepted upload of body, one minute after the create.
func (w *runWorld) upload(id remoterun.ConfigVersionID, body string) remoterun.Upload {
	sum := sha256.Sum256([]byte(body))

	return remoterun.Upload{
		At: now().Add(time.Minute), Capability: w.capability, Body: sum, ID: id,
		FileSet: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("the file set of "+body))), Reason: "",
	}
}

func (w *runWorld) run(id remoterun.ID) remoterun.Run {
	return remoterun.Run{
		CreatedAt: now().Add(2 * time.Minute), EndedAt: time.Time{}, ID: id, Workspace: w.wsAcme,
		Config: runConfig, CreatedBy: principal, Message: "plan from the CLI", End: remoterun.NotEnded, Reason: "",
	}
}

func (w *runWorld) end() remoterun.End {
	return remoterun.End{
		At: now().Add(3 * time.Minute), ID: runID, End: remoterun.Errored, Reason: "the job did not start",
	}
}

func (w *runWorld) mustConfig(t *testing.T, id remoterun.ConfigVersionID) remoterun.ConfigVersion {
	t.Helper()

	cv := w.config(id)
	if err := w.CreateConfigVersion(t.Context(), cv, w.acme); err != nil {
		t.Fatalf("create configuration version: %v", err)
	}

	return cv
}

func (w *runWorld) mustUploaded(t *testing.T) remoterun.ConfigVersion {
	t.Helper()

	w.mustConfig(t, runConfig)

	cv, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig, "content"), w.acme)
	if err != nil {
		t.Fatalf("finish upload: %v", err)
	}

	return cv
}

func (w *runWorld) mustRun(t *testing.T) remoterun.Run {
	t.Helper()

	w.mustUploaded(t)

	r := w.run(runID)
	if err := w.CreateRemoteRun(t.Context(), r, w.acme); err != nil {
		t.Fatalf("create run: %v", err)
	}

	return r
}

func (w *runWorld) wantConfig(t *testing.T, want remoterun.ConfigVersion) {
	t.Helper()

	got, err := w.GetConfigVersion(t.Context(), want.ID)
	if err != nil || got != want {
		t.Errorf("stored configuration version = %+v, %v, want %+v", got, err, want)
	}
}

func (w *runWorld) wantRun(t *testing.T, want remoterun.Run) {
	t.Helper()

	got, err := w.GetRemoteRun(t.Context(), want.ID)
	if err != nil || got != want {
		t.Errorf("stored run = %+v, %v, want %+v", got, err, want)
	}
}

func (w *runWorld) countEntries(t *testing.T) int {
	t.Helper()

	l, err := w.List(t.Context(), w.acme.Namespace, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	return len(l.Entries)
}

func wantErr(t *testing.T, what string, got, want error) {
	t.Helper()

	if !errors.Is(got, want) {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func runConfigRoundTrip(t *testing.T, w *runWorld) {
	t.Helper()

	cv := w.mustConfig(t, runConfig)
	w.wantConfig(t, cv)

	full := w.config(runConfig2)
	full.Speculative = false

	if err := w.CreateConfigVersion(t.Context(), full, w.acme); err != nil {
		t.Fatalf("create: %v", err)
	}

	w.wantConfig(t, full)

	_, err := w.GetConfigVersion(t.Context(), "cv-unknown")
	wantErr(t, "read of an unknown version", err, remoterun.ErrVersionNotFound)
}

func runConfigHostile(t *testing.T, w *runWorld) {
	t.Helper()

	cases := map[string]func(cv *remoterun.ConfigVersion){
		noID:                   func(cv *remoterun.ConfigVersion) { cv.ID = "" },
		"ID of a run":          func(cv *remoterun.ConfigVersion) { cv.ID = "run-0123456789" },
		"prefix only":          func(cv *remoterun.ConfigVersion) { cv.ID = "cv-" },
		"path in the ID":       func(cv *remoterun.ConfigVersion) { cv.ID = "cv-../../etc" },
		"long ID":              func(cv *remoterun.ConfigVersion) { cv.ID = "cv-" + remoterun.ConfigVersionID(strings.Repeat("a", 62)) },
		"no workspace":         func(cv *remoterun.ConfigVersion) { cv.Workspace = "" },
		"no creator":           func(cv *remoterun.ConfigVersion) { cv.CreatedBy = "" },
		noTime:                 func(cv *remoterun.ConfigVersion) { cv.CreatedAt = time.Time{} },
		badTime:                func(cv *remoterun.ConfigVersion) { cv.CreatedAt = cv.CreatedAt.Add(time.Microsecond) },
		epoch:                  func(cv *remoterun.ConfigVersion) { cv.CreatedAt = time.UnixMilli(0) },
		badBy:                  func(cv *remoterun.ConfigVersion) { cv.CreatedBy = nul },
		"creator not UTF-8":    func(cv *remoterun.ConfigVersion) { cv.CreatedBy = "a\xffb" },
		longBy:                 func(cv *remoterun.ConfigVersion) { cv.CreatedBy = strings.Repeat("a", 1025) },
		"NUL in the workspace": func(cv *remoterun.ConfigVersion) { cv.Workspace = nul },
		"end with a part of a millisecond": func(cv *remoterun.ConfigVersion) {
			cv.UploadExpiresAt = cv.UploadExpiresAt.Add(-time.Microsecond)
		},
		"no capability":        func(cv *remoterun.ConfigVersion) { cv.Upload = token.Digest{} },
		"no end":               func(cv *remoterun.ConfigVersion) { cv.UploadExpiresAt = time.Time{} },
		"end above the window": func(cv *remoterun.ConfigVersion) { cv.UploadExpiresAt = cv.UploadExpiresAt.Add(time.Second) },
		"uploaded":             func(cv *remoterun.ConfigVersion) { cv.Status = remoterun.ConfigUploaded },
		"file set":             func(cv *remoterun.ConfigVersion) { cv.FileSet = "sha256:00" },
		"reason":               func(cv *remoterun.ConfigVersion) { cv.Reason = reason },
		"body":                 func(cv *remoterun.ConfigVersion) { cv.BodyMAC[0] = 1 },
		"time of an upload":    func(cv *remoterun.ConfigVersion) { cv.UploadedAt = now() },
	}

	for name, change := range cases {
		cv := w.config(runConfig)
		change(&cv)
		wantErr(t, name, w.CreateConfigVersion(t.Context(), cv, w.acme), remoterun.ErrInvalid)
	}

	_, err := w.GetConfigVersion(t.Context(), runConfig)
	wantErr(t, "read after the refusals", err, remoterun.ErrVersionNotFound)
}

// runConfigExists proves that a create never replaces a version, also not one of
// another workspace.
func runConfigExists(t *testing.T, w *runWorld) {
	t.Helper()

	want := w.mustUploaded(t)

	for name, ws := range map[string]workspace.ID{"same workspace": w.wsAcme, "another workspace": w.wsAcme2} {
		cv := w.config(runConfig)
		cv.Workspace = ws
		wantErr(t, name, w.CreateConfigVersion(t.Context(), cv, w.acme), remoterun.ErrVersionExists)
	}

	w.wantConfig(t, want)
}

// runInvalidIDs proves that a hostile ID reads as missing, and never as an error
// of the driver.
func runInvalidIDs(t *testing.T, w *runWorld) {
	t.Helper()

	for _, id := range []string{"", nul, "a\xffb", "cv-../x", "run-../x", strings.Repeat("a", 1<<16)} {
		_, err := w.GetConfigVersion(t.Context(), remoterun.ConfigVersionID(id))
		wantErr(t, "read of a version", err, remoterun.ErrVersionNotFound)

		_, err = w.FinishConfigUpload(t.Context(), w.upload(remoterun.ConfigVersionID(id), "content"), w.acme)
		wantErr(t, "upload to a version", err, remoterun.ErrVersionNotFound)

		_, err = w.GetRemoteRun(t.Context(), remoterun.ID(id))
		wantErr(t, "read of a run", err, remoterun.ErrNotFound)
	}
}

func runConfigOtherNamespace(t *testing.T, w *runWorld) {
	t.Helper()

	cv := w.config(runConfig)
	wantErr(t, "create with the fence of another namespace",
		w.CreateConfigVersion(t.Context(), cv, w.other), workspace.ErrNotFound)

	cv.Workspace = "ws-unknown"
	wantErr(t, "create for an unknown workspace", w.CreateConfigVersion(t.Context(), cv, w.acme), workspace.ErrNotFound)

	w.mustConfig(t, runConfig)

	_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig, "content"), w.other)
	wantErr(t, "upload with the fence of another namespace", err, remoterun.ErrVersionNotFound)
}

func runConfigLimit(t *testing.T, w *runWorld) {
	t.Helper()

	id := func(i int) remoterun.ConfigVersionID { return remoterun.ConfigVersionID(fmt.Sprintf("cv-limit%d", i)) }

	for i := range remoterun.MaxPendingVersions {
		w.mustConfig(t, id(i))
	}

	next := w.config(runConfig)
	wantErr(t, "create above the limit",
		w.CreateConfigVersion(t.Context(), next, w.acme), remoterun.ErrTooManyVersions)

	sibling := next
	sibling.Workspace = w.wsAcme2

	if err := w.CreateConfigVersion(t.Context(), sibling, w.acme); err != nil {
		t.Errorf("create in another workspace: %v", err)
	}

	// An upload makes room for one version.
	if _, err := w.FinishConfigUpload(t.Context(), w.upload(id(0), "content"), w.acme); err != nil {
		t.Fatalf("finish upload: %v", err)
	}

	w.mustConfig(t, runConfig2)

	// A version whose capability expired does not count.
	late := w.config("cv-late")
	late.CreatedAt = now().Add(remoterun.UploadWindow)
	late.UploadExpiresAt = late.CreatedAt.Add(remoterun.UploadWindow)

	if err := w.CreateConfigVersion(t.Context(), late, w.acme); err != nil {
		t.Errorf("create after the others expired: %v", err)
	}
}

// macOf returns the MAC that a store must keep for the upload u.
func macOf(u *remoterun.Upload) remoterun.BodyMAC {
	h := hmac.New(sha256.New, []byte(u.Capability.Reveal()))
	h.Write(u.Body[:])

	return remoterun.BodyMAC(h.Sum(nil))
}

// runUploadGuess proves that the stored MAC does not tell whether a guess of the
// content is right: it is neither the hash of the content nor a MAC with a key
// that the version holds. The digest of the file set is not part of this test: it
// has no key.
func runUploadGuess(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustConfig(t, runConfig)
	u := w.upload(runConfig, "content")

	got, err := w.FinishConfigUpload(t.Context(), u, w.acme)
	if err != nil {
		t.Fatalf("finish upload: %v", err)
	}

	raw := sha256.Sum256([]byte("content"))
	guesses := map[string][]byte{"the hash of the content": raw[:]}

	for name, key := range map[string][]byte{
		"an empty key": nil, "the stored digest as the key": got.Upload[:],
		"the text of the stored digest as the key": fmt.Appendf(nil, "%x", got.Upload[:]),
		"the ID as the key":                        []byte(got.ID),
	} {
		h := hmac.New(sha256.New, key)
		h.Write(raw[:])
		guesses[name] = h.Sum(nil)
	}

	for name, guess := range guesses {
		if bytes.Equal(guess, got.BodyMAC[:]) {
			t.Errorf("the stored version confirms the content with %s", name)
		}
	}
}

// runUploadTokenOnce proves that one capability takes one content.
func runUploadTokenOnce(t *testing.T, w *runWorld) {
	t.Helper()

	want := w.mustConfig(t, runConfig)
	first := w.upload(runConfig, "content")
	want.Status, want.BodyMAC, want.UploadedAt = remoterun.ConfigUploaded, macOf(&first), first.At
	want.FileSet = first.FileSet

	if got, err := w.FinishConfigUpload(t.Context(), first, w.acme); err != nil || got != want {
		t.Fatalf("first upload = %+v, %v, want %+v", got, err, want)
	}

	again := first
	again.At = first.At.Add(time.Minute)

	if got, err := w.FinishConfigUpload(t.Context(), again, w.acme); err != nil || got != want {
		t.Errorf("same bytes again = %+v, %v, want no change", got, err)
	}

	_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig, "other content"), w.acme)
	wantErr(t, "other bytes with the same capability", err, remoterun.ErrUploadDenied)

	refused := w.upload(runConfig, "bad content")
	refused.FileSet, refused.Reason = "", "entry 1 is not a regular file"

	_, err = w.FinishConfigUpload(t.Context(), refused, w.acme)
	wantErr(t, "refused bytes after an accepted upload", err, remoterun.ErrUploadDenied)

	w.wantConfig(t, want)
}

// runUploadTokenExpired proves that a capability ends at its time, also for
// the bytes that the version already has.
func runUploadTokenExpired(t *testing.T, w *runWorld) {
	t.Helper()

	cv := w.mustConfig(t, runConfig)

	for name, at := range map[string]time.Time{
		"at the end": cv.UploadExpiresAt, "after the end": cv.UploadExpiresAt.Add(time.Hour),
	} {
		u := w.upload(runConfig, "content")
		u.At = at

		_, err := w.FinishConfigUpload(t.Context(), u, w.acme)
		wantErr(t, "upload "+name, err, remoterun.ErrUploadDenied)
	}

	w.wantConfig(t, cv)

	last := w.upload(runConfig, "content")
	last.At = cv.UploadExpiresAt.Add(-time.Millisecond)

	if _, err := w.FinishConfigUpload(t.Context(), last, w.acme); err != nil {
		t.Fatalf("upload before the end: %v", err)
	}

	last.At = cv.UploadExpiresAt

	_, err := w.FinishConfigUpload(t.Context(), last, w.acme)
	wantErr(t, "same bytes after the end", err, remoterun.ErrUploadDenied)
}

func runUploadRefused(t *testing.T, w *runWorld) {
	t.Helper()

	want := w.mustConfig(t, runConfig)
	u := w.upload(runConfig, "bad content")
	u.FileSet, u.Reason = "", "entry 3 is a device"
	want.Status, want.BodyMAC, want.UploadedAt, want.Reason = remoterun.ConfigErrored, macOf(&u), u.At, u.Reason

	for range 2 {
		if got, err := w.FinishConfigUpload(t.Context(), u, w.acme); err != nil || got != want {
			t.Errorf("refused upload = %+v, %v, want %+v", got, err, want)
		}
	}

	_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig, "content"), w.acme)
	wantErr(t, "good bytes after a refused upload", err, remoterun.ErrUploadDenied)
	w.wantConfig(t, want)
}

func runUploadHostile(t *testing.T, w *runWorld) {
	t.Helper()

	cv := w.mustConfig(t, runConfig)

	stranger, err := token.New()
	if err != nil {
		t.Fatalf("new token: %v", err)
	}

	cases := map[string]struct {
		change func(u *remoterun.Upload)
		want   error
	}{
		"unknown version":   {func(u *remoterun.Upload) { u.ID = "cv-unknown" }, remoterun.ErrVersionNotFound},
		"wrong capability":  {func(u *remoterun.Upload) { u.Capability = stranger }, remoterun.ErrUploadDenied},
		"no capability":     {func(u *remoterun.Upload) { u.Capability = token.Token{} }, remoterun.ErrUploadDenied},
		"no result":         {func(u *remoterun.Upload) { u.FileSet = "" }, remoterun.ErrInvalid},
		"two results":       {func(u *remoterun.Upload) { u.Reason = reason }, remoterun.ErrInvalid},
		"digest of no form": {func(u *remoterun.Upload) { u.FileSet = "sha256:../x" }, remoterun.ErrInvalid},
		"other hash":        {func(u *remoterun.Upload) { u.FileSet = "md5" + u.FileSet[6:] }, remoterun.ErrInvalid},
		"large letters": {
			func(u *remoterun.Upload) { u.FileSet = "sha256:" + strings.Repeat("A", 64) }, remoterun.ErrInvalid,
		},
		noTime:    {func(u *remoterun.Upload) { u.At = time.Time{} }, remoterun.ErrInvalid},
		badTime:   {func(u *remoterun.Upload) { u.At = u.At.Add(time.Microsecond) }, remoterun.ErrInvalid},
		epoch:     {func(u *remoterun.Upload) { u.At = time.UnixMilli(0) }, remoterun.ErrInvalid},
		"no body": {func(u *remoterun.Upload) { u.Body = [sha256.Size]byte{} }, remoterun.ErrInvalid},
		"long reason": {
			func(u *remoterun.Upload) { u.FileSet, u.Reason = "", strings.Repeat("a", 1025) },
			remoterun.ErrInvalid,
		},
		"NUL in the reason": {
			func(u *remoterun.Upload) { u.FileSet, u.Reason = "", nul }, remoterun.ErrInvalid,
		},
	}

	for name, c := range cases {
		u := w.upload(runConfig, "content")
		c.change(&u)

		_, uploadErr := w.FinishConfigUpload(t.Context(), u, w.acme)
		wantErr(t, name, uploadErr, c.want)
	}

	w.wantConfig(t, cv)
}

// inParallel runs do runParts times at the same time and returns the errors.
func inParallel(do func(i int) error) []error {
	errs := make([]error, runParts)

	var wg sync.WaitGroup

	for i := range runParts {
		wg.Go(func() { errs[i] = do(i) })
	}

	wg.Wait()

	return errs
}

func runUploadParallel(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustConfig(t, runConfig)

	won := -1

	for i, err := range inParallel(func(i int) error {
		_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig, fmt.Sprintf("content %d", i)), w.acme)

		return err
	}) {
		switch {
		case err == nil && won < 0:
			won = i
		case err == nil:
			t.Errorf("uploads %d and %d both took the version", won, i)
		default:
			wantErr(t, "the losing upload", err, remoterun.ErrUploadDenied)
		}
	}

	got, err := w.GetConfigVersion(t.Context(), runConfig)
	if winner := w.upload(runConfig, fmt.Sprintf("content %d", won)); err != nil || got.BodyMAC != macOf(&winner) {
		t.Errorf("stored body is not the body of the upload %d that won (error %v)", won, err)
	}
}

// runUploadParallelSame proves that each of several uploads of the same bytes at
// the same time gets the stored version: the later ones see the first.
func runUploadParallelSame(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustConfig(t, runConfig)

	for _, err := range inParallel(func(int) error {
		_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig, "content"), w.acme)

		return err
	}) {
		if err != nil {
			t.Errorf("upload of the same bytes: %v", err)
		}
	}
}

func runRoundTrip(t *testing.T, w *runWorld) {
	t.Helper()

	r := w.mustRun(t)
	w.wantRun(t, r)

	_, err := w.GetRemoteRun(t.Context(), "run-unknown")
	wantErr(t, "read of an unknown run", err, remoterun.ErrNotFound)

	wantErr(t, "second run with the same ID",
		w.CreateRemoteRun(t.Context(), r, w.acme), remoterun.ErrExists)

	empty := w.run("run-second")
	empty.Message = ""

	if createErr := w.CreateRemoteRun(t.Context(), empty, w.acme); createErr != nil {
		t.Errorf("second run of one version with no message: %v", createErr)
	}
}

func runHostile(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustUploaded(t)

	cases := map[string]func(r *remoterun.Run){
		noID:                 func(r *remoterun.Run) { r.ID = "" },
		"ID of a job":        func(r *remoterun.Run) { r.ID = "job-0123456789" },
		"path in the ID":     func(r *remoterun.Run) { r.ID = "run-../x" },
		"no version":         func(r *remoterun.Run) { r.Config = "" },
		"no workspace":       func(r *remoterun.Run) { r.Workspace = "" },
		"no creator":         func(r *remoterun.Run) { r.CreatedBy = "" },
		noTime:               func(r *remoterun.Run) { r.CreatedAt = time.Time{} },
		badTime:              func(r *remoterun.Run) { r.CreatedAt = r.CreatedAt.Add(time.Microsecond) },
		epoch:                func(r *remoterun.Run) { r.CreatedAt = time.UnixMilli(0) },
		badBy:                func(r *remoterun.Run) { r.CreatedBy = nul },
		longBy:               func(r *remoterun.Run) { r.CreatedBy = strings.Repeat("a", 1025) },
		"long message":       func(r *remoterun.Run) { r.Message = strings.Repeat("a", remoterun.MaxMessageBytes+1) },
		"NUL in the message": func(r *remoterun.Run) { r.Message = nul },
		"message not UTF-8":  func(r *remoterun.Run) { r.Message = "a\xffb" },
		"ended":              func(r *remoterun.Run) { r.End = remoterun.Canceled },
		"reason":             func(r *remoterun.Run) { r.Reason = reason },
		"time of an end":     func(r *remoterun.Run) { r.EndedAt = now() },
	}

	for name, change := range cases {
		r := w.run(runID)
		change(&r)
		wantErr(t, name, w.CreateRemoteRun(t.Context(), r, w.acme), remoterun.ErrInvalid)
	}

	if _, total, err := w.ListRemoteRuns(t.Context(), w.wsAcme, remoterun.Page{Offset: 0, Limit: 1}); err != nil ||
		total != 0 {
		t.Errorf("runs after the refusals = %d, %v, want 0", total, err)
	}
}

// runOtherWorkspace proves that a run never takes the configuration of another
// workspace: it would plan with files that its caller may not read.
func runOtherWorkspace(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustUploaded(t)

	sibling := w.run(runID)
	sibling.Workspace = w.wsAcme2
	wantErr(t, "run in another workspace of the namespace",
		w.CreateRemoteRun(t.Context(), sibling, w.acme), remoterun.ErrVersionNotFound)

	foreign := w.run(runID)
	foreign.Workspace = w.wsOther
	wantErr(t, "run in a workspace of another namespace",
		w.CreateRemoteRun(t.Context(), foreign, w.other), remoterun.ErrVersionNotFound)
	wantErr(t, "run with the fence of another namespace",
		w.CreateRemoteRun(t.Context(), w.run(runID), w.other), workspace.ErrNotFound)

	// The answer must not say that the version of the other workspace waits.
	w.mustConfig(t, runConfig2)

	pending := sibling
	pending.Config = runConfig2
	wantErr(t, "run of a version that waits in another workspace",
		w.CreateRemoteRun(t.Context(), pending, w.acme), remoterun.ErrVersionNotFound)

	unknown := w.run(runID)
	unknown.Config = "cv-unknown"
	wantErr(t, "run of an unknown version",
		w.CreateRemoteRun(t.Context(), unknown, w.acme), remoterun.ErrVersionNotFound)
}

func runNotReady(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustConfig(t, runConfig)
	wantErr(t, "run of a version that waits",
		w.CreateRemoteRun(t.Context(), w.run(runID), w.acme), remoterun.ErrVersionNotReady)

	u := w.upload(runConfig, "content")
	u.FileSet, u.Reason = "", "entry 1 is a device"

	if _, err := w.FinishConfigUpload(t.Context(), u, w.acme); err != nil {
		t.Fatalf("finish upload: %v", err)
	}

	wantErr(t, "run of a version in error",
		w.CreateRemoteRun(t.Context(), w.run(runID), w.acme), remoterun.ErrVersionNotReady)
}

func runList(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustUploaded(t)

	// The last two have the same time: the ID orders them.
	for i, id := range []remoterun.ID{"run-c", "run-a", "run-b"} {
		r := w.run(id)
		r.CreatedAt = r.CreatedAt.Add(time.Duration(min(i, 1)) * time.Second)

		if err := w.CreateRemoteRun(t.Context(), r, w.acme); err != nil {
			t.Fatalf("create run: %v", err)
		}
	}

	for name, c := range map[string]struct {
		page remoterun.Page
		want string
	}{
		"all":                {remoterun.Page{Offset: 0, Limit: 10}, "run-b run-a run-c"},
		"second page":        {remoterun.Page{Offset: 1, Limit: 1}, "run-a"},
		"after the last":     {remoterun.Page{Offset: 3, Limit: 1}, ""},
		"no limit":           {remoterun.Page{Offset: 0, Limit: 0}, ""},
		"negative limit":     {remoterun.Page{Offset: 0, Limit: -1}, ""},
		"negative offset":    {remoterun.Page{Offset: -5, Limit: 1}, "run-b"},
		"offset far too big": {remoterun.Page{Offset: 1 << 40, Limit: 1 << 40}, ""},
	} {
		runs, total, err := w.ListRemoteRuns(t.Context(), w.wsAcme, c.page)
		ids := make([]string, 0, len(runs))

		for i := range runs {
			ids = append(ids, string(runs[i].ID))
		}

		if got := strings.Join(ids, " "); err != nil || got != c.want || total != 3 {
			t.Errorf("%s = %q of %d, %v, want %q of 3", name, got, total, err, c.want)
		}
	}

	runs, total, err := w.ListRemoteRuns(t.Context(), w.wsAcme2, remoterun.Page{Offset: 0, Limit: 10})
	if err != nil || len(runs) != 0 || total != 0 {
		t.Errorf("runs of another workspace = %d of %d, %v, want none", len(runs), total, err)
	}
}

func runEnd(t *testing.T, w *runWorld) {
	t.Helper()

	want := w.mustRun(t)
	before, end := w.countEntries(t), w.end()
	want.End, want.Reason, want.EndedAt = end.End, end.Reason, end.At

	if got, err := w.EndRemoteRun(t.Context(), end, entry(w.acme), w.acme); err != nil || got != want {
		t.Fatalf("end = %+v, %v, want %+v", got, err, want)
	}

	later := end
	later.End, later.Reason, later.At = remoterun.Canceled, "canceled later", end.At.Add(time.Minute)

	if got, err := w.EndRemoteRun(t.Context(), later, entry(w.acme), w.acme); err != nil || got != want {
		t.Errorf("second end = %+v, %v, want the first end", got, err)
	}

	w.wantRun(t, want)

	if got := w.countEntries(t) - before; got != 1 {
		t.Errorf("audit entries of two ends = %d, want 1", got)
	}
}

func runEndHostile(t *testing.T, w *runWorld) {
	t.Helper()

	want := w.mustRun(t)
	before := w.countEntries(t)

	for name, change := range map[string]func(e *remoterun.End){
		noID:                func(e *remoterun.End) { e.ID = "" },
		"no end":            func(e *remoterun.End) { e.End = remoterun.NotEnded },
		"unknown end":       func(e *remoterun.End) { e.End = "applied" },
		"no reason":         func(e *remoterun.End) { e.Reason = "" },
		"long reason":       func(e *remoterun.End) { e.Reason = strings.Repeat("a", 1025) },
		"NUL in the reason": func(e *remoterun.End) { e.Reason = nul },
		noTime:              func(e *remoterun.End) { e.At = time.Time{} },
		badTime:             func(e *remoterun.End) { e.At = e.At.Add(time.Microsecond) },
		epoch:               func(e *remoterun.End) { e.At = time.UnixMilli(0) },
	} {
		end := w.end()
		change(&end)

		_, err := w.EndRemoteRun(t.Context(), end, entry(w.acme), w.acme)
		wantErr(t, name, err, remoterun.ErrInvalid)
	}

	unknown := w.end()
	unknown.ID = "run-unknown"

	_, err := w.EndRemoteRun(t.Context(), unknown, entry(w.acme), w.acme)
	wantErr(t, "end of an unknown run", err, remoterun.ErrNotFound)

	_, err = w.EndRemoteRun(t.Context(), w.end(), entry(w.other), w.other)
	wantErr(t, "end with the fence of another namespace", err, remoterun.ErrNotFound)

	_, err = w.EndRemoteRun(t.Context(), w.end(), entry(w.other), w.acme)
	wantErr(t, "entry of another namespace", err, audit.ErrInvalidEntry)

	w.wantRun(t, want)

	if got := w.countEntries(t) - before; got != 0 {
		t.Errorf("audit entries of the refused ends = %d, want 0", got)
	}
}

func runEndParallel(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustRun(t)
	before := w.countEntries(t)

	for _, err := range inParallel(func(i int) error {
		end := w.end()
		end.Reason = fmt.Sprintf("reason %d", i)
		_, err := w.EndRemoteRun(t.Context(), end, entry(w.acme), w.acme)

		return err
	}) {
		if err != nil {
			t.Errorf("parallel end: %v", err)
		}
	}

	if got := w.countEntries(t) - before; got != 1 {
		t.Errorf("audit entries of parallel ends = %d, want 1", got)
	}
}

// runEndWithJob proves that a run whose job exists gets no end of its own: it
// would show an end while its job runs.
func runEndWithJob(t *testing.T, w *runWorld) {
	t.Helper()

	want := w.mustRun(t)
	if err := w.CreateJob(t.Context(), newJob(t, w, want.ID), w.acme); err != nil {
		t.Fatalf("create job: %v", err)
	}

	before := w.countEntries(t)

	_, err := w.EndRemoteRun(t.Context(), w.end(), entry(w.acme), w.acme)
	wantErr(t, "end of a run with a job", err, remoterun.ErrHasJob)
	w.wantRun(t, want)

	if got := w.countEntries(t) - before; got != 0 {
		t.Errorf("audit entries of the refused end = %d, want 0", got)
	}
}

// newJob returns a queued plan job of the run id.
func newJob(t *testing.T, w *runWorld, id remoterun.ID) *job.Job {
	t.Helper()

	object, err := identity.UnitObject("opentofu", w.acme.Namespace, string(network))
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	var spec job.Spec
	spec.Unit = object.WithUnitID(w.wsAcme.String())
	spec.Operation, spec.Executor = job.OperationPlan, job.ExecutorRunner

	var phase job.Phase
	phase.Kind = job.PhasePlan

	var j job.Job
	j.ID, j.Spec, j.Phases = job.ID(id.JobID()), spec, []job.Phase{phase}
	j.State, j.Wait, j.StartedBy = job.StateQueued, job.WaitNone, principal
	j.Source, j.Verification = job.SourceAPI, job.VerificationNone

	return &j
}

func runStaleFence(t *testing.T, w *runWorld) {
	t.Helper()

	missing := w.acme
	missing.Namespace = "missing"
	wantErr(t, "create in a namespace that does not exist",
		w.CreateConfigVersion(t.Context(), w.config("cv-missing"), missing), namespace.ErrNotFound)

	stale := w.acme
	stale.FailoverVersion++

	run := w.mustRun(t)
	cv := w.mustConfig(t, runConfig2)

	wantErr(t, "create version", w.CreateConfigVersion(t.Context(), w.config("cv-stale"), stale), namespace.ErrFenced)
	wantErr(t, "create run", w.CreateRemoteRun(t.Context(), w.run("run-stale"), stale), namespace.ErrFenced)

	_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig2, "content"), stale)
	wantErr(t, "finish upload", err, namespace.ErrFenced)

	_, err = w.EndRemoteRun(t.Context(), w.end(), entry(w.acme), stale)
	wantErr(t, "end run", err, namespace.ErrFenced)

	w.wantConfig(t, cv)
	w.wantRun(t, run)
}

func runDeletedWorkspace(t *testing.T, w *runWorld) {
	t.Helper()

	w.mustRun(t)
	w.mustConfig(t, runConfig2)

	ref := workspace.Ref{Namespace: w.acme.Namespace, Name: network}
	deletion := inventory.Deletion{Entry: entry(w.acme), PurgeAfter: now().Add(time.Hour)}

	if err := w.DeleteWorkspace(t.Context(), ref, noState(t, w.wsAcme), w.acme, deletion); err != nil {
		t.Fatalf("delete workspace: %v", err)
	}

	wantErr(t, "create version", w.CreateConfigVersion(t.Context(), w.config("cv-new"), w.acme), workspace.ErrNotFound)
	wantErr(t, "create run", w.CreateRemoteRun(t.Context(), w.run("run-new"), w.acme), workspace.ErrNotFound)

	_, err := w.FinishConfigUpload(t.Context(), w.upload(runConfig2, "content"), w.acme)
	wantErr(t, "finish upload", err, remoterun.ErrVersionNotFound)

	_, err = w.EndRemoteRun(t.Context(), w.end(), entry(w.acme), w.acme)
	wantErr(t, "end run", err, remoterun.ErrNotFound)
}

// noState returns the guard of the delete of the workspace id, which has no
// state version.
func noState(t *testing.T, id workspace.ID) workspace.DeleteGuard {
	t.Helper()

	checked, err := workspace.NewCheckedState(id, "", workspace.ResourcesNone)
	if err != nil {
		t.Fatalf("checked state of %s: %v", id, err)
	}

	return workspace.DeleteGuard{State: checked, Mode: workspace.DeleteSafe}
}
