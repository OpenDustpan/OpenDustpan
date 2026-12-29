package job_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

const (
	headCommit = "0123456789abcdef0123456789abcdef01234567"
	nextCommit = "89abcdef0123456789abcdef0123456789abcdef"
	// hostText stands for a text of the Git host that holds a token.
	hostText = "ghs_hosttoken"
)

var errHost = errors.New("answer: " + hostText)

// commit is an answer of the Git host.
type commit struct {
	ID     string
	Branch bool
}

// codePorts gives the commits, the source filter and the source store of a rig.
type codePorts struct {
	*svcStore

	filterErr error
	resolve   func(ctx context.Context) (commit, error)
	entries   []audit.Entry
	asked     []job.Location
	// named is the commit that the Git host finds for a commit ID.
	named string
	// fetched are the filters of the starts that asked for a snapshot.
	fetched  []source.Filter
	storeErr error
	// onKey runs at the lookup of a key, which comes after the policy. It can be nil.
	onKey func()
}

func (p *codePorts) Commit(
	ctx context.Context, e audit.Entry, _ namespace.Name, loc job.Location,
) (string, bool, error) {
	p.entries, p.asked = append(p.entries, e), append(p.asked, loc)

	c, err := p.resolve(ctx)
	if err == nil && loc.Revision != "" {
		return p.named, false, nil
	}

	return c.ID, c.Branch, err
}

func (p *codePorts) Filter(context.Context, namespace.Name) (source.Filter, error) {
	return codeFilter(), p.filterErr
}

func (p *codePorts) JobOfKey(_ context.Context, _ namespace.Name, key string) (job.Job, bool, error) {
	if p.onKey != nil {
		p.onKey()
	}

	j, ok := p.keys[key]

	return j, ok, p.keyErr
}

func (p *codePorts) CreateWithSource(
	ctx context.Context, w *job.SourceWrite,
) (job.Job, bool, error) {
	p.fetched = append(p.fetched, w.Filter)
	if p.storeErr != nil {
		return job.Job{}, false, p.storeErr
	}

	return p.Create(ctx, *w.Job, w.Dispatch, w.Fence, w.Entries)
}

func codeFilter() source.Filter {
	return source.Filter{Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: []string{"main"}}
}

// newCodePorts returns ports whose resolver answers c and err.
func newCodePorts(c commit, err error) *codePorts {
	return &codePorts{
		svcStore: nil, filterErr: nil, entries: nil, asked: nil, named: nextCommit, fetched: nil, storeErr: nil,
		onKey:   nil,
		resolve: func(context.Context) (commit, error) { return c, err },
	}
}

// install puts p into a rig whose planner plans the location that at returns.
func (p *codePorts) install(at func(req *job.StartRequest) job.Location) rigOption {
	return func(cfg *job.ServiceConfig, r *rig) {
		p.svcStore = r.store
		cfg.Store = p
		cfg.ResolveCommit, cfg.SourceFilter = p.Commit, p.Filter

		plan := r.planner.spec
		r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
			s := plan(u, req)
			s.Location = at(req)

			return s
		}
	}
}

// codeRig returns a rig whose planner plans the location of the request, and
// whose resolver answers c and err.
func codeRig(t *testing.T, c commit, err error, opts ...rigOption) (*rig, *codePorts) {
	t.Helper()

	p := newCodePorts(c, err)
	ofRequest := func(req *job.StartRequest) job.Location { return req.Location }

	return newRig(t, append([]rigOption{p.install(ofRequest)}, opts...)...), p
}

func codeRequest(r *rig, ref, revision string) job.StartRequest {
	req := r.plan("")
	req.Location = job.Location{
		Connection: "gh-1", Repository: "acme/infra", Ref: ref, Directory: "", Revision: revision,
	}

	return req
}

func branchHead() commit { return commit{ID: headCommit, Branch: true} }

func changesOf(e *audit.Entry) map[string]string {
	out := map[string]string{}
	for _, c := range e.Changes {
		out[c.Key] = c.New
	}

	return out
}

// TestStartResolvesCommit proves that a start stores the commit of its ref, says
// how it got the commit, and asks for the snapshot with the filter of the
// namespace.
func TestStartResolvesCommit(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		commit commit
		want   job.RevisionSource
	}{
		{"a branch", branchHead(), job.RevisionBranch},
		{"a tag", commit{ID: headCommit, Branch: false}, job.RevisionRef},
		{"a sha256 repository", commit{ID: strings.Repeat("ab", 32), Branch: true}, job.RevisionBranch},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, p := codeRig(t, tt.commit, nil)

			j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
			if err != nil {
				t.Fatalf("StartOnce = %v", err)
			}

			if j.Spec.Location.Revision != tt.commit.ID || j.Spec.RevisionSource() != tt.want {
				t.Errorf("the job has commit %q from %q", j.Spec.Location.Revision, j.Spec.RevisionSource())
			}

			if len(p.fetched) != 1 || !p.fetched[0].Protects("main") {
				t.Errorf("the store got the filters %+v, want the filter of the namespace", p.fetched)
			}

			checkCodeEntries(t, r, p, tt.commit.ID, tt.want)
		})
	}
}

// checkCodeEntries checks the audit entry of the start of ada and the entry that
// the resolver got.
func checkCodeEntries(t *testing.T, r *rig, p *codePorts, commit string, from job.RevisionSource) {
	t.Helper()

	got := changesOf(&r.store.creates[0].entries[0])
	if got["commit"] != commit || got["commit-source"] != string(from) ||
		got["source-snapshot"] != "linked" {
		t.Errorf("the audit entry says %v", got)
	}

	if e := p.entries[0]; e.Subject != "ada" || e.Action != string(job.ActionUnitRunPlan) ||
		e.Object != r.unit.String() {
		t.Errorf("the resolver got the entry %+v, want the start of ada", e)
	}
}

// TestStartRefusesJobWithNoSource proves that a start refuses a job whose launcher
// could start no step: a runner job that names a commit gets its code from the
// server alone. No job exists after the refusal, and the server asks no Git host.
func TestStartRefusesJobWithNoSource(t *testing.T) {
	t.Parallel()

	noFetch := func(cfg *job.ServiceConfig, _ *rig) { cfg.SourceFilter = nil }
	noHost := func(cfg *job.ServiceConfig, _ *rig) { cfg.ResolveCommit, cfg.SourceFilter = nil, nil }

	for _, tt := range []struct {
		name, connection, revision, text string
		opts                             []rigOption
	}{
		{"a server that fetches no code", "gh-1", "", "does not get code", []rigOption{noFetch}},
		{"a commit and no connection", "", headCommit, "needs a connection", nil},
		{"a commit on a server with no Git host", "", headCommit, "needs a connection", []rigOption{noHost}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, p := codeRig(t, branchHead(), nil, tt.opts...)
			req := codeRequest(r, "main", tt.revision)
			req.Location.Connection = tt.connection

			_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
			if !errors.Is(err, job.ErrUnsupported) || !strings.Contains(fmt.Sprint(err), tt.text) {
				t.Errorf("StartOnce = %v, want ErrUnsupported with %q", err, tt.text)
			}

			if len(p.asked) != 0 || len(r.store.creates) != 0 {
				t.Errorf("%d calls of the Git host and %d jobs, want none", len(p.asked), len(r.store.creates))
			}
		})
	}
}

// TestStartUnknownRef proves that a ref that does not exist refuses the start
// with its name and the repository, and that no job exists.
func TestStartUnknownRef(t *testing.T) {
	t.Parallel()

	r, _ := codeRig(t, commit{ID: "", Branch: false}, errors.Join(job.ErrRefNotFound, errHost))

	_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "gone", ""))

	missing, ok := errors.AsType[*job.RefNotFoundError](err)
	if !ok || !strings.Contains(missing.Error(), `"gone"`) || !strings.Contains(missing.Error(), `"acme/infra"`) {
		t.Fatalf("StartOnce = %v, want a RefNotFoundError that names the ref and the repository", err)
	}

	if strings.Contains(err.Error(), hostText) || len(r.store.creates) != 0 {
		t.Errorf("error %q, %d jobs; want no text of the Git host and no job", err, len(r.store.creates))
	}
}

// TestStartResolveErrors proves the error of a start for each failure of the
// resolver, that no text of the Git host is in it, and that no job exists.
func TestStartResolveErrors(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		err  error
		want error
	}{
		{"no answer", errors.Join(&job.SourceUnavailableError{After: time.Minute}, errHost), job.ErrSourceUnavailable},
		{"a refused connection", errors.Join(identity.ErrDenied, errHost), identity.ErrDenied},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, _ := codeRig(t, commit{ID: "", Branch: false}, tt.err)

			_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
			if !errors.Is(err, tt.want) || strings.Contains(err.Error(), hostText) || len(r.store.creates) != 0 {
				t.Errorf("StartOnce = %v with %d jobs, want %v with no job", err, len(r.store.creates), tt.want)
			}

			if u, ok := errors.AsType[*job.SourceUnavailableError](err); ok && u.After != time.Minute {
				t.Errorf("After = %s, want the wait of the Git host", u.After)
			}
		})
	}
}

// TestStartResolveTimeLimit proves that a Git host that never answers ends the
// start with an error that a caller can retry.
func TestStartResolveTimeLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r, p := codeRig(t, branchHead(), nil)
		p.resolve = func(ctx context.Context) (commit, error) {
			<-ctx.Done()

			return commit{ID: "", Branch: false}, ctx.Err()
		}

		_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
		if !errors.Is(err, job.ErrSourceUnavailable) || len(r.store.creates) != 0 {
			t.Errorf("StartOnce = %v, want ErrSourceUnavailable and no job", err)
		}
	})
}

// TestStartRefusesHostileCommit proves that the service checks the answer of the
// Git host itself.
func TestStartRefusesHostileCommit(t *testing.T) {
	t.Parallel()

	for _, id := range []string{
		"", "main", headCommit[:39], headCommit + "0", strings.ToUpper(headCommit), headCommit[:39] + "\n",
		"--upload-pack=" + headCommit[:26], strings.Repeat("a", 1<<16),
	} {
		r, _ := codeRig(t, commit{ID: id, Branch: true}, nil)

		_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
		if !errors.Is(err, job.ErrSourceUnavailable) || len(r.store.creates) != 0 {
			t.Errorf("a commit of %d bytes: StartOnce = %v, want ErrSourceUnavailable and no job", len(id), err)
		}
	}
}

// TestStartRefNamesCommit proves that a commit ID in the ref never counts as the
// commit of a ref, and that a branch with a hex name does.
func TestStartRefNamesCommit(t *testing.T) {
	t.Parallel()

	for _, ref := range []string{headCommit, headCommit[:7], headCommit[:4], strings.ToUpper(headCommit[:12])} {
		r, _ := codeRig(t, commit{ID: headCommit, Branch: false}, nil)

		_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, ref, ""))
		if !errors.Is(err, job.ErrRefNotFound) || len(r.store.creates) != 0 {
			t.Errorf("ref %q: StartOnce = %v, want ErrRefNotFound and no job", ref, err)
		}
	}

	r, _ := codeRig(t, branchHead(), nil)

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, headCommit[:7], ""))
	if err != nil || j.Spec.RevisionSource() != job.RevisionBranch {
		t.Errorf("a branch with a hex name = %q, %v; want its head", j.Spec.RevisionSource(), err)
	}
}

// TestStartResolvedCommitKeepsRefProtected proves that a resolved commit does not
// change the protected flag, and that a ref with the name of a protected branch
// that is not a branch starts no job.
func TestStartResolvedCommitKeepsRefProtected(t *testing.T) {
	t.Parallel()

	protect := func(cfg *job.ServiceConfig, _ *rig) { cfg.RefProtected = protectMain{} }

	for ref, want := range map[string]bool{"main": true, "dev": false} {
		r, _ := codeRig(t, branchHead(), nil, protect)

		j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, ref, ""))
		if err != nil || j.Spec.RefProtected != want {
			t.Errorf("ref %s: RefProtected = %v, error %v; want %v", ref, j.Spec.RefProtected, err, want)
		}
	}

	r, _ := codeRig(t, commit{ID: headCommit, Branch: false}, nil, protect)
	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", "")); !errors.Is(
		err, job.ErrRefNotFound,
	) || len(r.store.creates) != 0 {
		t.Errorf("a tag with the name of a protected branch = %v, want ErrRefNotFound and no job", err)
	}
}

type protectMain struct{}

func (protectMain) RefProtected(_ context.Context, _ namespace.Name, ref string) (bool, error) {
	return ref == "main", nil
}

// TestStartNamedCommit proves that a commit that the request names is a full
// commit ID, never counts as resolved or protected, and asks no Git host.
func TestStartNamedCommit(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil, func(cfg *job.ServiceConfig, _ *rig) { cfg.RefProtected = protectMain{} })

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", nextCommit))
	if err != nil {
		t.Fatalf("StartOnce = %v", err)
	}

	if j.Spec.Location.Revision != nextCommit || j.Spec.RevisionSource() != job.RevisionRequest ||
		j.Spec.RefProtected || len(p.asked) != 1 || p.asked[0].Revision != nextCommit || len(p.fetched) != 1 {
		t.Errorf("commit %q from %q, protected %v, %d calls to the Git host, %d snapshots", j.Spec.Location.Revision,
			j.Spec.RevisionSource(), j.Spec.RefProtected, len(p.asked), len(p.fetched))
	}

	for _, short := range []string{nextCommit[:7], nextCommit[:39], strings.Repeat("a", 63)} {
		bad, _ := codeRig(t, branchHead(), nil)

		_, _, err = bad.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(bad, "main", short))
		if !errors.Is(err, job.ErrInvalid) || len(bad.store.creates) != 0 {
			t.Errorf("revision %q: StartOnce = %v, want ErrInvalid and no job", short, err)
		}
	}
}

// TestStartPlannerCannotSetRevisionSource proves that the service clears the
// source of the commit that a planner sets.
func TestStartPlannerCannotSetRevisionSource(t *testing.T) {
	t.Parallel()

	r, _ := codeRig(t, branchHead(), nil)

	plan := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := plan(u, req)

		forged, err := s.WithRevisionSource(job.RevisionBranch)
		if err != nil {
			t.Errorf("WithRevisionSource = %v", err)
		}

		return forged
	}

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", nextCommit))
	if err != nil || j.Spec.RevisionSource() != job.RevisionRequest {
		t.Errorf("the source of the commit = %q, error %v; want request", j.Spec.RevisionSource(), err)
	}
}

// TestStartAuthorizesBeforeTheGitHost proves that a caller whose start is refused
// makes no call to the Git host, so the answer tells nothing about its refs.
func TestStartAuthorizesBeforeTheGitHost(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		who   string
		setUp func(r *rig)
	}{
		{"no right on the unit", "bob", func(*rig) {}},
		{"no right to name a location", "ada", func(r *rig) {
			delete(r.authz.allow, string(job.ActionUnitDefineSteps)+" "+r.unit.String())
		}},
		{"a policy that denies", "ada", func(r *rig) { r.decider.decision.Allow = false }},
		{"an enforced gate", "ada", func(r *rig) {
			r.gates.enforced = []job.EnforcedGate{{Scope: "s", ID: "g", Point: "change.propose"}}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, p := codeRig(t, commit{ID: "", Branch: false}, job.ErrRefNotFound)
			tt.setUp(r)

			_, _, err := r.svc.StartOnce(t.Context(), actorOf(tt.who), codeRequest(r, "gone", ""))
			if err == nil || errors.Is(err, job.ErrRefNotFound) || len(p.asked) != 0 {
				t.Errorf("StartOnce = %v with %d calls to the Git host, want a refusal and no call", err, len(p.asked))
			}
		})
	}
}

// TestStartReplayAsksNoGitHost proves that a retry gives the first job after the
// branch moved, with no call to the Git host and no second snapshot, and that
// another request with the key conflicts.
func TestStartReplayAsksNoGitHost(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)

	req := codeRequest(r, "main", "")
	req.IdempotencyKey = "key"

	first, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil || !created {
		t.Fatalf("StartOnce = created %v, error %v", created, err)
	}

	p.resolve = func(context.Context) (commit, error) { return commit{ID: nextCommit, Branch: true}, nil }

	again, created, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil || created || again.ID != first.ID || again.Spec.Location.Revision != headCommit {
		t.Errorf("the retry = %s at %q, created %v, error %v; want the first job", again.ID,
			again.Spec.Location.Revision, created, err)
	}

	if len(p.asked) != 1 || len(p.fetched) != 1 {
		t.Errorf("%d calls to the Git host and %d snapshots, want one of each", len(p.asked), len(p.fetched))
	}

	req.Location.Ref = "dev"
	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req); !errors.Is(err, job.ErrKeyConflict) {
		t.Errorf("another ref with the key = %v, want ErrKeyConflict", err)
	}
}

// TestStartReplayChecksTheUnit proves that a key of a job of a deleted unit gives a
// conflict, and not that job, for a new unit with the same name.
func TestStartReplayChecksTheUnit(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)

	req := codeRequest(r, "main", "")
	req.IdempotencyKey = "key"

	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req); err != nil {
		t.Fatalf("StartOnce = %v", err)
	}

	for key, j := range p.keys {
		j.Spec.Unit = r.unit.WithUnitID("unt-deleted")
		p.keys[key] = j
	}

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if !errors.Is(err, job.ErrKeyConflict) || j.ID != "" || len(p.asked) != 1 {
		t.Errorf("StartOnce = the job %q, %v; want ErrKeyConflict and no job", j.ID, err)
	}
}

// TestStartQueuedJobKeepsItsSnapshot proves that the second write of a start on a
// busy unit asks for the snapshot too.
func TestStartQueuedJobKeepsItsSnapshot(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)
	r.store.createErrs = []error{job.ErrUnitBusy}

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
	if err != nil || j.Wait != job.WaitUnitBusy || len(p.fetched) != 2 {
		t.Errorf("StartOnce = wait %q, error %v, %d snapshot writes; want a queued job and 2", j.Wait, err,
			len(p.fetched))
	}
}

// TestStartSourceFailures proves that an unreadable filter and a lost snapshot
// start no job.
func TestStartSourceFailures(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)
	p.filterErr = errHost

	_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
	if !errors.Is(err, job.ErrSourceFilterUnavailable) || len(p.asked) != 0 || len(r.store.creates) != 0 {
		t.Errorf("an unreadable filter = %v, want ErrSourceFilterUnavailable, no call and no job", err)
	}

	r, p = codeRig(t, branchHead(), nil)
	p.storeErr = job.ErrSourceUnavailable

	_, _, err = r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
	if !errors.Is(err, job.ErrSourceUnavailable) || len(r.store.creates) != 0 {
		t.Errorf("a lost snapshot = %v, want ErrSourceUnavailable and no job", err)
	}
}

// TestStartWithNoConnectionAsksNoGitHost proves that a location with no
// connection stays as planned.
func TestStartWithNoConnectionAsksNoGitHost(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)

	req := codeRequest(r, "main", "")
	req.Location.Connection = ""

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil || j.Spec.Location.Revision != "" || j.Spec.RevisionSource() != job.RevisionNone ||
		len(p.asked) != 0 || len(p.fetched) != 0 {
		t.Errorf("commit %q, error %v, %d calls, %d snapshots; want none", j.Spec.Location.Revision, err, len(p.asked),
			len(p.fetched))
	}
}

// TestWithRevisionSource proves the check of a stored source of a commit.
func TestWithRevisionSource(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		revision string
		from     job.RevisionSource
		ok       bool
	}{
		{"", job.RevisionNone, true},
		{"", job.RevisionBranch, false},
		{"", job.RevisionRequest, false},
		{"abcdef0", job.RevisionNone, true},
		{"abcdef0", job.RevisionRequest, false},
		{"abcdef0", job.RevisionServer, false},
		{strings.ToUpper(nextCommit), job.RevisionRequest, false},
		{headCommit, job.RevisionRequest, true},
		{headCommit, job.RevisionServer, true},
		{"abcdef0", job.RevisionBranch, false},
		{"abcdef0", job.RevisionRef, false},
		{headCommit, job.RevisionBranch, true},
		{headCommit, "trusted", false},
	} {
		var s job.Spec
		s.Location.Revision = tt.revision

		got, err := s.WithRevisionSource(tt.from)
		if (err == nil) != tt.ok || (tt.ok && got.RevisionSource() != tt.from) ||
			(!tt.ok && got.RevisionSource() != "") {
			t.Errorf("WithRevisionSource(%q) of %q = %q, %v", tt.from, tt.revision, got.RevisionSource(), err)
		}
	}
}

// TestStartRefusesUnknownNamedCommit proves that a commit of a request does not
// skip the Git host: each failure of the call stops the start.
func TestStartRefusesUnknownNamedCommit(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		named string
		err   error
		want  error
	}{
		{"the Git host finds no commit", "", job.ErrRefNotFound, job.ErrRefNotFound},
		{"a branch has the ID as its name", headCommit, nil, job.ErrRefNotFound},
		{"an answer that is no commit ID", "main", nil, job.ErrSourceUnavailable},
		{"no answer", "", job.ErrSourceUnavailable, job.ErrSourceUnavailable},
		{"a refused connection", "", identity.ErrDenied, identity.ErrDenied},
		{"an unknown error", "", errHost, errHost},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, p := codeRig(t, branchHead(), tt.err)
			p.named = tt.named

			_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", nextCommit))
			if !errors.Is(err, tt.want) || len(p.asked) != 1 || len(r.store.creates) != 0 {
				t.Errorf("StartOnce = %v with %d calls and %d jobs, want %v, one call and no job", err, len(p.asked),
					len(r.store.creates), tt.want)
			}
		})
	}
}

// planCommit makes the planner of r choose commit, with the forged source branch.
func planCommit(t *testing.T, r *rig, commit string) {
	t.Helper()

	plan := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := plan(u, req)
		s.Location.Revision = commit

		forged, err := s.WithRevisionSource(job.RevisionBranch)
		if err != nil {
			t.Errorf("WithRevisionSource = %v", err)
		}

		return forged
	}
}

// TestStartKeepsPlannedCommit proves that the commit of the planner stays as it
// is while the branch has another head, that the server asks no Git host for it,
// and that it does not count as the commit of the branch.
func TestStartKeepsPlannedCommit(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil, func(cfg *job.ServiceConfig, _ *rig) { cfg.RefProtected = protectMain{} })
	planCommit(t, r, nextCommit)

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
	if err != nil {
		t.Fatalf("StartOnce = %v", err)
	}

	if j.Spec.Location.Revision != nextCommit || j.Spec.RevisionSource() != job.RevisionServer ||
		j.Spec.RefProtected || len(p.asked) != 0 {
		t.Errorf("commit %q from %q, protected %v, %d calls to the Git host; want the commit of the planner",
			j.Spec.Location.Revision, j.Spec.RevisionSource(), j.Spec.RefProtected, len(p.asked))
	}

	got := changesOf(&r.store.creates[0].entries[0])
	if got["commit"] != nextCommit || got["commit-source"] != "server" {
		t.Errorf("the audit entry has the changes %v, want the commit of the server", got)
	}
}

// TestStartPlannerCannotReplaceNamedCommit proves that a commit of a request never
// counts as the commit of the planner, also when the planner returns another one.
func TestStartPlannerCannotReplaceNamedCommit(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil)
	planCommit(t, r, headCommit)

	_, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", nextCommit))
	if err == nil || len(r.store.creates) != 0 || len(p.asked) != 0 {
		t.Errorf("StartOnce = %v with %d jobs, want an error and no job", err, len(r.store.creates))
	}
}

// TestStartFetchesForRunnersAlone proves that a job that does not run on a runner
// gets its commit and no source snapshot.
func TestStartFetchesForRunnersAlone(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil, func(cfg *job.ServiceConfig, _ *rig) {
		cfg.Executors = []job.Executor{svcExecutor{kind: job.ExecutorWriteBack, err: nil}}
	})
	r.authz.allow[string(job.ActionUnitWriteBack)+" "+r.unit.String()] = true

	plan := r.planner.spec
	r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
		s := plan(u, req)
		s.Executor = job.ExecutorWriteBack

		return s
	}

	req := codeRequest(r, "main", "")
	req.Operation = job.OperationApply

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), req)
	if err != nil || j.Spec.Location.Revision != headCommit || len(p.fetched) != 0 {
		t.Errorf("StartOnce = commit %q, error %v, %d snapshots; want the commit and no snapshot",
			j.Spec.Location.Revision, err, len(p.fetched))
	}
}
