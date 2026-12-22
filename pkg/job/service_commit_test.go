package job_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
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

// codePorts is the job.CommitResolver, the job.SourceStore and the
// job.SourceFilters of a rig.
type codePorts struct {
	store     *svcStore
	filterErr error
	resolve   func(ctx context.Context) (job.Commit, error)
	entries   []audit.Entry
	asked     []job.Location
	// fetched are the filters of the starts that asked for a snapshot.
	fetched  []source.Filter
	storeErr error
}

func (p *codePorts) Resolve(
	ctx context.Context, e audit.Entry, _ namespace.Name, loc job.Location,
) (job.Commit, error) {
	p.entries, p.asked = append(p.entries, e), append(p.asked, loc)

	return p.resolve(ctx)
}

func (p *codePorts) Filter(context.Context, namespace.Name) (source.Filter, error) {
	return codeFilter(), p.filterErr
}

func (p *codePorts) JobOfKey(_ context.Context, _ namespace.Name, key string) (job.Job, bool, error) {
	j, ok := p.store.keys[key]

	return j, ok, nil
}

func (p *codePorts) CreateWithSource(
	ctx context.Context, j *job.Job, d *durable.StartRequest, f source.Filter, fence namespace.Fence, e []audit.Entry,
) (job.Job, bool, error) {
	p.fetched = append(p.fetched, f)
	if p.storeErr != nil {
		return job.Job{}, false, p.storeErr
	}

	return p.store.Create(ctx, *j, d, fence, e)
}

func codeFilter() source.Filter {
	return source.Filter{Submodules: nil, LargeFiles: nil, FailOnDenied: false, ProtectedBranches: []string{"main"}}
}

// codeRig returns a rig whose planner plans the location of the request, and
// whose resolver answers c and err.
func codeRig(t *testing.T, c job.Commit, err error, opts ...rigOption) (*rig, *codePorts) {
	t.Helper()

	p := &codePorts{
		store: nil, filterErr: nil, entries: nil, asked: nil, fetched: nil, storeErr: nil,
		resolve: func(context.Context) (job.Commit, error) { return c, err },
	}

	r := newRig(t, append([]rigOption{func(cfg *job.ServiceConfig, r *rig) {
		p.store = r.store
		cfg.Source = &job.SourceConfig{Commits: p, Store: p, Filters: p}

		plan := r.planner.spec
		r.planner.spec = func(u identity.Object, req *job.StartRequest) job.Spec {
			s := plan(u, req)
			s.Location = req.Location

			return s
		}
	}}, opts...)...)

	return r, p
}

func codeRequest(r *rig, ref, revision string) job.StartRequest {
	req := r.plan("")
	req.Location = job.Location{
		Connection: "gh-1", Repository: "acme/infra", Ref: ref, Directory: "", Revision: revision,
	}

	return req
}

func branchHead() job.Commit { return job.Commit{ID: headCommit, Branch: true} }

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
		commit job.Commit
		want   job.RevisionSource
	}{
		{"a branch", branchHead(), job.RevisionBranch},
		{"a tag", job.Commit{ID: headCommit, Branch: false}, job.RevisionRef},
		{"a sha256 repository", job.Commit{ID: strings.Repeat("ab", 32), Branch: true}, job.RevisionBranch},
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

			got := changesOf(&r.store.creates[0].entries[0])
			if got["commit"] != tt.commit.ID || got["commit-source"] != string(tt.want) ||
				got["source-snapshot"] != "linked" {
				t.Errorf("the audit entry says %v", got)
			}

			if e := p.entries[0]; e.Subject != "ada" || e.Action != string(job.ActionUnitRunPlan) ||
				e.Object != r.unit.String() {
				t.Errorf("the resolver got the entry %+v, want the start of ada", e)
			}
		})
	}
}

// TestStartWithNoFetchSaysSo proves that a server that fetches no code fixes the
// commit and says in the audit entry that the job has no snapshot.
func TestStartWithNoFetchSaysSo(t *testing.T) {
	t.Parallel()

	r, p := codeRig(t, branchHead(), nil, func(cfg *job.ServiceConfig, _ *rig) { cfg.Source.Filters = nil })

	j, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", ""))
	if err != nil || j.Spec.Location.Revision != headCommit {
		t.Fatalf("StartOnce = commit %q, error %v", j.Spec.Location.Revision, err)
	}

	got := changesOf(&r.store.creates[0].entries[0])
	if len(p.fetched) != 0 || !strings.HasPrefix(got["source-snapshot"], "none:") {
		t.Errorf("snapshots %d, audit %v; want no snapshot and an entry that says so", len(p.fetched), got)
	}
}

// TestStartUnknownRef proves that a ref that does not exist refuses the start
// with its name and the repository, and that no job exists.
func TestStartUnknownRef(t *testing.T) {
	t.Parallel()

	r, _ := codeRig(t, job.Commit{ID: "", Branch: false}, errors.Join(job.ErrRefNotFound, errHost))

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

			r, _ := codeRig(t, job.Commit{ID: "", Branch: false}, tt.err)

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
		p.resolve = func(ctx context.Context) (job.Commit, error) {
			select {
			case <-ctx.Done():
				return job.Commit{ID: "", Branch: false}, ctx.Err()
			case <-time.After(time.Hour):
				return branchHead(), nil
			}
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
		r, _ := codeRig(t, job.Commit{ID: id, Branch: true}, nil)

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
		r, _ := codeRig(t, job.Commit{ID: headCommit, Branch: false}, nil)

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

	r, _ := codeRig(t, job.Commit{ID: headCommit, Branch: false}, nil, protect)
	if _, _, err := r.svc.StartOnce(t.Context(), actorOf("ada"), codeRequest(r, "main", "")); !errors.Is(
		err, job.ErrRefNotFound) || len(r.store.creates) != 0 {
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
		j.Spec.RefProtected || len(p.asked) != 0 || len(p.fetched) != 1 {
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

			r, p := codeRig(t, job.Commit{ID: "", Branch: false}, job.ErrRefNotFound)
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

	p.resolve = func(context.Context) (job.Commit, error) { return job.Commit{ID: nextCommit, Branch: true}, nil }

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
		{"abcdef0", job.RevisionRequest, true},
		{"abcdef0", job.RevisionBranch, false},
		{"abcdef0", job.RevisionRef, false},
		{headCommit, job.RevisionBranch, true},
		{headCommit, "trusted", false},
	} {
		var s job.Spec
		s.Location.Revision = tt.revision

		got, err := s.WithRevisionSource(tt.from)
		if (err == nil) != tt.ok || (tt.ok && got.RevisionSource() != tt.from) || (!tt.ok && got.RevisionSource() != "") {
			t.Errorf("WithRevisionSource(%q) of %q = %q, %v", tt.from, tt.revision, got.RevisionSource(), err)
		}
	}
}

// TestNewServiceNeedsTheSourcePorts proves that a half source configuration is
// refused.
func TestNewServiceNeedsTheSourcePorts(t *testing.T) {
	t.Parallel()

	_, p := codeRig(t, branchHead(), nil)

	for _, c := range []*job.SourceConfig{
		{Commits: nil, Store: p, Filters: nil}, {Commits: p, Store: nil, Filters: nil},
	} {
		var err error

		newRig(t, func(cfg *job.ServiceConfig, _ *rig) {
			half := *cfg
			half.Source = c
			_, err = job.NewService(half)
		})

		if !errors.Is(err, job.ErrInvalid) {
			t.Errorf("NewService with half a source configuration = %v, want ErrInvalid", err)
		}
	}
}
