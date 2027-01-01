package runnerapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// changeEvent is the key of the change that names the event of an audit entry.
const changeEvent = "event"

// join registers a runner key with a join token. The join token and the
// signature of the new key authenticate it.
func (h *Handler) join(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	parsed, err := h.parseJoin(r, c.body)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	req, joining, hash := parsed.request, parsed.joining, parsed.hash

	now := h.now()

	tok, pool, err := h.usableJoin(r, hash, now)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if req.Pool != pool.ID {
		h.writeError(ctx, w, h.refuseJoin(r, joinRefusedPool, tok.ID,
			fmt.Errorf("%w: the join token is for another pool", runner.ErrInvalid)))

		return
	}

	challenge := runner.JoinChallenge(h.serverURL, pool.ID, req.Name, req.Token)
	if !ed25519.Verify(req.PublicKey, challenge, req.Proof) {
		h.writeError(ctx, w, h.refuseJoin(r, joinRefusedChallenge, tok.ID,
			fmt.Errorf("%w: the signature of the join challenge does not match the key", runner.ErrBadProof)))

		return
	}

	ns, err := h.namespaces.WritableHere(ctx, pool.Namespace)
	if err != nil {
		h.writeError(ctx, w, h.refuseJoin(r, joinStoreReason(err), tok.ID, err))

		return
	}

	// Defense in depth: Join checks the use and the expiry of the token again, in the
	// transaction that marks it used. That check does not rely on usableJoin, which
	// two joins at the same time can both pass.
	joined, err := h.members.Join(ctx, runner.Joining{TokenSHA256: hash, Request: joining, At: now}, ns.Fence(),
		func(j *runner.Joined) []audit.Entry { return []audit.Entry{h.joinEntry(r, &tok, &pool, j, now)} })
	if err != nil {
		h.writeError(ctx, w, h.refuseJoin(r, joinStoreReason(err), tok.ID, err))

		return
	}

	h.noteRunner(ctx, joined.Runner.ID, parsed.ignored)
	h.writeJSON(ctx, w, http.StatusOK, protocol.JoinResponse{
		Runner: joined.Runner.ID, Pool: pool.ID, Namespace: pool.Namespace.String(),
		KeyExpires:  joined.Runner.Key.CreatedAt.Add(runner.MaxKeyAge),
		Lease:       protocol.FromStd(pool.EffectiveLease()),
		Concurrency: pool.EffectiveConcurrency(),
	})
}

// usableJoin returns the join token with the hash and its pool, when the token can
// register a runner at now, and marks the caller as verified. A used, revoked or
// expired token proves nothing, so its refusal comes before the mark.
func (h *Handler) usableJoin(r *http.Request, hash string, now time.Time) (runner.JoinToken, runner.Pool, error) {
	var (
		noToken runner.JoinToken
		noPool  runner.Pool
	)

	tok, pool, err := h.members.LookupJoin(r.Context(), hash)
	if err != nil {
		return noToken, noPool, h.refuseJoin(r, joinStoreReason(err), "", err)
	}

	if err = tok.CheckUse(now); err != nil {
		return noToken, noPool, h.refuseJoin(r, joinStoreReason(err), tok.ID, fmt.Errorf("check join token: %w", err))
	}

	markVerified(r.Context())

	return tok, pool, nil
}

// parsedJoin is a checked join: the request, the request as the domain
// checks it, and the hash of the join token.
type parsedJoin struct {
	request protocol.JoinRequest
	joining runner.JoinRequest
	hash    string
	// ignored is the number of members of the body that the server does not know.
	ignored int
}

// parseJoin decodes and checks the body of a join.
func (h *Handler) parseJoin(r *http.Request, body []byte) (parsedJoin, error) {
	var none parsedJoin

	req := protocol.JoinRequest{
		Token: "", Pool: "", Name: "", Kind: "", Isolation: "", Labels: nil, PublicKey: nil, Proof: nil,
	}

	ignored, err := decodeBody(body, &req)
	if err != nil {
		h.refuseBody(r, actionJoinRefused, "")
		return none, err
	}

	// Defense in depth: checkProtocol parses the same header for each route;
	// this check stays so that a caller that skips checkProtocol cannot store a
	// runner with no release.
	rel, err := h.clientRelease(protocol.HeaderRelease+" header", r.Header.Get(protocol.HeaderRelease))
	if err != nil {
		return none, h.refuseJoin(r, requestRefusedRelease, "", err)
	}

	joining := runner.JoinRequest{
		Token: req.Token, Name: req.Name, Kind: runner.Kind(req.Kind), Isolation: runner.Isolation(req.Isolation),
		Labels: req.Labels, Release: rel, Key: runner.Key{Public: req.PublicKey, CreatedAt: time.Time{}},
		Proof: req.Proof,
	}
	if err = joining.Validate(); err != nil {
		return none, h.refuseJoin(r, joinRefusedRequest, "", fmt.Errorf("check join request: %w", err))
	}

	return parsedJoin{request: req, joining: joining, hash: sha256Hex(req.Token), ignored: ignored}, nil
}

// joinEntry returns the audit entry of a join. It holds IDs, names, the
// release and the ID of the key, never a token or a key.
func (h *Handler) joinEntry(
	r *http.Request, tok *runner.JoinToken, pool *runner.Pool, j *runner.Joined, now time.Time,
) audit.Entry {
	event := runner.JoinEvent(j)
	rule := runner.AuditRules()[event]

	e := h.entry(r, pool.Namespace, tok.ID, rule, now)
	e.ObjectID = pool.ID
	e.Changes = []audit.Change{
		{Key: changeEvent, Old: nil, New: string(event), Layer: "", TakesEffect: ""},
		{Key: "runner", Old: nil, New: j.Runner.ID, Layer: "", TakesEffect: ""},
		{Key: "name", Old: nil, New: j.Runner.Name, Layer: "", TakesEffect: ""},
		{Key: "release", Old: nil, New: j.Runner.Release.String(), Layer: "", TakesEffect: ""},
		{Key: "isolation", Old: nil, New: string(j.Runner.Isolation), Layer: "", TakesEffect: ""},
		{Key: "keyID", Old: nil, New: j.Runner.Key.ID(), Layer: "", TakesEffect: ""},
	}

	if j.Rejoined {
		e.Changes[len(e.Changes)-1].Old = &j.PreviousKeyID
		e.Changes = append(e.Changes,
			audit.Change{
				Key: "endedClaims", Old: nil, New: strings.Join(j.EndedClaims, ","), Layer: "", TakesEffect: "",
			})
	}

	return e
}

// entry returns the audit entry of a change in ns by subject.
func (h *Handler) entry(
	r *http.Request, ns namespace.Name, subject string, rule runner.AuditRule, at time.Time,
) audit.Entry {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	return audit.Entry{
		At: at, Namespace: ns, Subject: subject, IDPSubject: "", TokenID: "", Action: string(rule.Action),
		Object: identity.NamespaceObject(ns).String(), Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(),
		Channel: facts.Channel(), Kind: rule.Kind, Outcome: audit.OutcomeSuccess,
		RequestID: facts.RequestID(), ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: "", JobID: "", Reason: "",
		Origin: nil,
	}
}

// fenceOf returns the fence of the namespace of the runner.
func (h *Handler) fenceOf(r *http.Request, ns namespace.Name) (namespace.Fence, error) {
	n, err := h.namespaces.WritableHere(r.Context(), ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("namespace of the runner: %w", err)
	}

	return n.Fence(), nil
}

// rotate replaces the key of the runner. The proof header holds the
// signature of the current key (or of the previous key, for a retry), and
// the body holds the new key and its signature of the rotation challenge.
func (h *Handler) rotate(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	var req protocol.RotateRequest
	ignored, err := decodeBody(c.body, &req)
	if err != nil {
		h.refuseBody(r, "runner.rotate.refused", c.runner.ID)
		h.writeError(ctx, w, err)

		return
	}

	h.noteRunner(ctx, c.runner.ID, ignored)

	now := h.now()
	next := runner.Key{Public: req.PublicKey, CreatedAt: now}

	if err = next.Validate(); err != nil {
		h.writeError(ctx, w, h.refuseRotate(r, rotateRefusedKey, c.runner.ID, err))

		return
	}

	if !ed25519.Verify(next.Public, runner.RotateChallenge(c.runner.ID, next), req.NextProof) {
		h.writeError(ctx, w, h.refuseRotate(r, rotateRefusedProof, c.runner.ID,
			fmt.Errorf("%w: the signature of the rotation challenge does not match the new key", runner.ErrBadProof)))

		return
	}

	fence, err := h.fenceOf(r, c.runner.Namespace)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	rule := runner.AuditRules()[runner.EventKeyRotated]
	e := h.entry(r, c.runner.Namespace, c.runner.ID, rule, now)
	e.ObjectID = c.runner.Pool
	e.Changes = []audit.Change{
		{Key: changeEvent, Old: nil, New: string(runner.EventKeyRotated), Layer: "", TakesEffect: ""},
		{Key: "keyID", Old: new(c.runner.Key.ID()), New: next.ID(), Layer: "", TakesEffect: ""},
	}

	_, err = h.members.RotateKey(ctx, runner.Rotation{Runner: c.runner.ID, Signer: c.signer.ID(), Next: next}, fence,
		[]audit.Entry{e})
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// heartbeat records that the runner lives and tells it what changed: the
// claims that a cancel stops, the claims that are no longer live, the due
// rotation of its key and its drain.
func (h *Handler) heartbeat(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	var req protocol.Heartbeat
	ignored, err := decodeBody(c.body, &req)
	if err != nil {
		h.refuseBody(r, "runner.heartbeat.refused", c.runner.ID)
		h.writeError(ctx, w, err)

		return
	}

	h.noteRunner(ctx, c.runner.ID, ignored)

	if len(req.Claims) > runner.MaxConcurrency {
		h.writeError(ctx, w,
			fmt.Errorf("%w: a runner holds at most %d claims", runner.ErrInvalid, runner.MaxConcurrency))

		return
	}

	rel, err := runner.ParseRelease(r.Header.Get(protocol.HeaderRelease))
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	now := h.now()

	rn, err := h.members.Heartbeat(ctx, c.runner.ID, rel, now)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	resp := protocol.HeartbeatResponse{
		Cancel: nil, Lost: nil, RotateKey: rn.Key.RotationDue(now), Draining: rn.Draining,
	}

	for _, op := range req.Claims {
		info, err := h.claimState(r, rn.ID, op)
		if err != nil {
			h.writeError(ctx, w, err)

			return
		}

		if info.lost {
			resp.Lost = append(resp.Lost, op)
		}

		if info.canceled {
			resp.Cancel = append(resp.Cancel, op)
		}
	}

	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// claimInfo is what the store tells about a claim of a runner: whether the
// claim is lost, and whether a cancel stops its work.
type claimInfo struct {
	lost     bool
	canceled bool
}

// claimState returns the state of the claim of the runner on the operation.
// Without a store of operations, every claim is live.
func (h *Handler) claimState(r *http.Request, runnerID, operation string) (claimInfo, error) {
	if h.operations == nil {
		return claimInfo{lost: false, canceled: false}, nil
	}

	op, err := h.operations.Get(r.Context(), durable.ID(operation))
	if errors.Is(err, durable.ErrNotFound) {
		return claimInfo{lost: true, canceled: false}, nil
	}

	if err != nil {
		return claimInfo{lost: false, canceled: false}, fmt.Errorf("get operation: %w", err)
	}

	if op.State != durable.StateRunning || op.Claim.Owner != runnerID {
		return claimInfo{lost: true, canceled: false}, nil
	}

	_, err = h.handoffs.LookupClaim(r.Context(), op.Claim)

	switch {
	case errors.Is(err, runner.ErrClaimLost):
		return claimInfo{lost: true, canceled: false}, nil
	case err != nil && !errors.Is(err, runner.ErrNotFound):
		return claimInfo{lost: false, canceled: false}, fmt.Errorf("look up claim: %w", err)
	}

	return claimInfo{lost: false, canceled: op.CancelRequested}, nil
}

// poll long-polls for one phase or sweep of the pool of the runner. The
// server takes the kinds from the pool, never from the request. A runner has
// one poll at a time.
func (h *Handler) poll(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	var req protocol.PollRequest
	ignored, err := decodeBody(c.body, &req)
	if err != nil {
		h.refuseBody(r, "runner.poll.refused", c.runner.ID)
		h.writeError(ctx, w, err)

		return
	}

	h.noteRunner(ctx, c.runner.ID, ignored)

	if _, busy := h.polls.LoadOrStore(c.runner.ID, struct{}{}); busy {
		h.writeError(ctx, w, fmt.Errorf("%w: a runner has one poll at a time", runner.ErrLimit))

		return
	}

	defer h.polls.Delete(c.runner.ID)

	pool, err := h.pools.Pool(ctx, c.runner.Pool)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.waitForWork(w, r, &c.runner, &pool, req)
}

func (h *Handler) waitForWork(
	w http.ResponseWriter,
	r *http.Request,
	rn *runner.Runner,
	pool *runner.Pool,
	req protocol.PollRequest,
) {
	ctx := r.Context()
	kinds, err := runner.ClaimKinds(pool)
	if err != nil {
		h.writeError(ctx, w, err)
		return
	}
	// Subscribe before the first claim so a commit during the claim cannot be lost.
	wake, unsubscribe := h.subscribe(kinds)
	defer unsubscribe()
	tick := time.NewTicker(h.interval)
	defer tick.Stop()

	wait := min(max(req.Wait.Std(), 0), protocol.MaxPollWait)
	deadline := time.NewTimer(wait)

	defer deadline.Stop()

	// A wake or a tick can come with the stop signal. A server that exits takes
	// no new claim for a runner.
	for !h.stopped() {
		work, result, claimErr := h.pollOnce(r, rn, pool, req.AssignmentVersion)

		switch {
		case claimErr != nil:
			h.writeError(ctx, w, claimErr)

			return
		case result == pollWork:
			h.writeJSON(ctx, w, http.StatusOK, work)

			return
		case result == pollStop:
			w.WriteHeader(http.StatusNoContent)

			return
		}

		select {
		case <-ctx.Done():
			return
		case <-h.stopping:
		case <-deadline.C:
			w.WriteHeader(http.StatusNoContent)

			return
		case <-tick.C:
		case <-wake:
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// stopped reports whether the HTTP server shuts down.
func (h *Handler) stopped() bool {
	select {
	case <-h.stopping:
		return true
	default:
		return false
	}
}

// pollResult is what one try of a poll found.
type pollResult int

const (
	// pollIdle means no work now: the poll goes on until its deadline.
	pollIdle pollResult = iota
	// pollWork means the poll claimed work.
	pollWork
	// pollStop means the runner is retired: the poll ends.
	pollStop
)

// pollOnce tries one claim for the runner. A runner that is draining or
// retired now claims nothing: the server reads the runner again, because a
// drain or a retire may start during a long poll.
func (h *Handler) pollOnce(
	r *http.Request, caller *runner.Runner, pool *runner.Pool, assignmentVersion int,
) (protocol.Work, pollResult, error) {
	var none protocol.Work

	rn, err := h.members.Runner(r.Context(), caller.ID)
	if err != nil {
		return none, pollIdle, fmt.Errorf("select runner: %w", err)
	}

	if !rn.RetiredAt.IsZero() {
		return none, pollStop, nil
	}

	if rn.Draining {
		return none, pollIdle, nil
	}

	work, found, err := h.tryClaim(r, &rn, pool, assignmentVersion)
	if !found {
		return work, pollIdle, err
	}

	// A drain or a retire that committed during the claim gets the claim
	// back. The claim then comes before the drain, or the runner gets no work.
	after, err := h.members.Runner(r.Context(), caller.ID)
	if err == nil && !after.Draining && after.RetiredAt.IsZero() {
		return work, pollWork, nil
	}

	claim := durable.Claim{
		Operation: durable.ID(work.Operation), Owner: rn.ID, Token: work.Token, ExpiresAt: work.ExpiresAt,
	}
	if giveErr := h.giveBackPlain(r, &rn, claim); giveErr != nil && !errors.Is(giveErr, runner.ErrClaimLost) {
		h.logger.WarnContext(r.Context(), "release of a claim after a drain", slog.String("runner", rn.ID),
			slog.String("operation", work.Operation), slog.Any("error", giveErr))
	}

	if err != nil {
		return none, pollIdle, fmt.Errorf("select runner: %w", err)
	}

	if after.RetiredAt.IsZero() {
		return none, pollIdle, nil
	}
	return none, pollStop, nil
}

// tryClaim asks the claimer of the purpose of pool for one phase or sweep.
func (h *Handler) tryClaim(
	r *http.Request, rn *runner.Runner, pool *runner.Pool, assignmentVersion int,
) (protocol.Work, bool, error) {
	kinds, err := runner.ClaimKinds(pool)
	if err != nil {
		return protocol.Work{}, false, fmt.Errorf("claim kinds: %w", err)
	}

	// The claim never takes an operation above the assignment version that
	// the launcher reads.
	maxVersions := make(map[durable.Kind]int, len(kinds))
	for _, k := range kinds {
		maxVersions[k] = assignmentVersion
	}

	switch pool.Purpose {
	case runner.PurposeJobs:
		return h.claimPhase(r, rn, pool, kinds, maxVersions)
	case runner.PurposeSweeps:
		return h.claimSweep(r, rn, pool, kinds, maxVersions)
	default:
		return protocol.Work{}, false, fmt.Errorf("%w: unknown purpose %q", runner.ErrInvalid, pool.Purpose)
	}
}

// claimPhase takes one phase of the kinds for the runner and records the
// claim.
func (h *Handler) claimPhase(
	r *http.Request, rn *runner.Runner, pool *runner.Pool, kinds []durable.Kind, maxVersions map[durable.Kind]int,
) (protocol.Work, bool, error) {
	ctx := r.Context()

	var none protocol.Work

	if h.claimer == nil {
		return none, false, nil
	}

	lease := pool.EffectiveLease()

	// The labels come from the stored runner, which pollOnce read for this
	// try. A poll request carries no labels.
	a, err := h.claimer.Claim(ctx, job.ClaimRequest{
		Owner: rn.ID, Kinds: kinds, MaxVersions: maxVersions, Lease: lease, Labels: rn.Labels,
	})
	if errors.Is(err, durable.ErrNoWork) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("claim phase: %w", err)
	}

	claim := a.Claim

	// Defense in depth: the claim query of the store matches the required
	// labels in the transaction of the claim. This check stays so that a
	// claimer that does not match them cannot give the phase to this runner.
	if missing := a.Job.Spec.MissingLabels([]map[string]string{rn.Labels}); len(missing) > 0 {
		phase := job.PhaseClaim{Job: claim.Job, Phase: claim.Phase, Claim: claim.Claim, Fence: claim.Fence}
		relErr := h.claimer.Release(context.WithoutCancel(ctx), phase, job.ReleaseGiveBack)
		h.logger.WarnContext(ctx, "claim of a phase whose job requires labels that the runner does not hold",
			slog.String("runner", rn.ID), slog.String("job", string(claim.Job)),
			slog.String("operation", string(claim.Claim.Operation)), slog.Int("missing", len(missing)),
			slog.Any("release_error", relErr))

		return none, false, nil
	}

	limits := runner.LimitsFor(a.Job.Spec.Steps, phaseTimeLimit(&a.Job, claim.Phase))

	if err = h.handoffs.RecordClaim(ctx, claim.Claim, string(claim.Job), claim.Phase); err != nil {
		// Nothing else knows the claim, so release it now. Its lease would
		// block the operation until the lease ends.
		phase := job.PhaseClaim{Job: claim.Job, Phase: claim.Phase, Claim: claim.Claim, Fence: claim.Fence}
		if relErr := h.claimer.Release(context.WithoutCancel(ctx), phase, job.ReleaseGiveBack); relErr != nil {
			h.logger.WarnContext(ctx, "release of a claim that failed to record", slog.String("runner", rn.ID),
				slog.String("operation", string(claim.Claim.Operation)), slog.Any("error", relErr))
		}

		return none, false, fmt.Errorf("record claim: %w", err)
	}

	return protocol.Work{
		Operation: string(claim.Claim.Operation), Token: claim.Claim.Token, ExpiresAt: claim.Claim.ExpiresAt.UTC(),
		Lease: protocol.FromStd(lease), Job: string(claim.Job), Phase: claim.Phase, Sweep: "", Image: "",
		ServiceAccount: "", Deadline: protocol.FromStd(limits.Deadline), Grace: protocol.FromStd(limits.Grace),
		PodCheck: string(pool.EffectivePodCheck()),
	}, true, nil
}

// claimSweep takes one sweep of the kinds for the runner and records the
// claim. A refusal of the claim writes an audit entry and the poll answers 204
// (see recordSweepClaimFailure). A poll that finds no work writes no entry. An
// error of the sweep claimer that no sentinel matches is a failure of the
// server: the poll answers 500 and the handler writes one denial entry with
// the reason server-failure. The error writer logs the error.
func (h *Handler) claimSweep(
	r *http.Request, rn *runner.Runner, pool *runner.Pool, kinds []durable.Kind, maxVersions map[durable.Kind]int,
) (protocol.Work, bool, error) {
	ctx := r.Context()

	var none protocol.Work

	if h.sweeps == nil {
		return none, false, nil
	}

	lease := pool.EffectiveLease()

	s, err := h.sweeps.Claim(ctx, durable.ClaimRequest{
		Owner: rn.ID, Kinds: kinds, MaxVersions: maxVersions, Lease: lease,
		TakeCanceled: false,
	})
	if errors.Is(err, durable.ErrNoWork) {
		h.recordSweepClaimFailure(r, rn, pool, err)

		return none, false, nil
	}

	if err != nil {
		h.recordSweepClaimFailure(r, rn, pool, err)

		return none, false, fmt.Errorf("claim sweep: %w", err)
	}

	if err = h.handoffs.RecordClaim(ctx, s.Claim, "", 0); err != nil {
		if relErr := h.sweeps.Release(context.WithoutCancel(ctx), s.Claim, s.Fence); relErr != nil {
			h.logger.WarnContext(ctx, "release of a claim that failed to record", slog.String("runner", rn.ID),
				slog.String("operation", string(s.Claim.Operation)), slog.Any("error", relErr))
		}

		return none, false, fmt.Errorf("record claim: %w", err)
	}

	return protocol.Work{
		Operation: string(s.Claim.Operation), Token: s.Claim.Token, ExpiresAt: s.Claim.ExpiresAt.UTC(),
		Lease: protocol.FromStd(lease), Job: "", Phase: 0, Sweep: s.Work.Sweep, Image: s.Work.Image,
		ServiceAccount: "", Deadline: protocol.FromStd(s.Work.Deadline), Grace: protocol.FromStd(s.Work.Grace),
		PodCheck: string(pool.EffectivePodCheck()),
	}, true, nil
}

// liveClaim returns the live claim of the runner on the operation of the
// path, or runner.ErrClaimLost.
func (h *Handler) liveClaim(r *http.Request, rn *runner.Runner) (durable.Claim, durable.Operation, error) {
	if h.operations == nil {
		return durable.Claim{}, durable.Operation{}, fmt.Errorf(
			"%w: this server has no durable operations",
			runner.ErrNotFound,
		)
	}

	op, err := h.operations.Get(r.Context(), durable.ID(r.PathValue("operation")))
	if errors.Is(err, durable.ErrNotFound) {
		return durable.Claim{}, durable.Operation{}, runner.ErrNotFound
	}

	if err != nil {
		return durable.Claim{}, durable.Operation{}, fmt.Errorf("get operation: %w", err)
	}

	if op.State != durable.StateRunning {
		return durable.Claim{}, durable.Operation{}, runner.ErrClaimLost
	}

	if op.Claim.Owner != rn.ID {
		return durable.Claim{}, durable.Operation{}, runner.ErrWrongRunner
	}

	return op.Claim, op, nil
}

// handoff issues the handoff token of the launcher session of a claim of the
// runner.
func (h *Handler) handoff(w http.ResponseWriter, r *http.Request, c *call) {
	h.issueHandoff(w, r, c, runner.SessionKindLauncher)
}

// issueHandoff issues a handoff token of the kind for a claim of the runner.
// The kind comes from the route, never from the request.
func (h *Handler) issueHandoff(w http.ResponseWriter, r *http.Request, c *call, kind runner.SessionKind) {
	ctx := r.Context()

	claim, op, err := h.liveClaim(r, &c.runner)
	if err != nil {
		h.recordHandoffClaimRefusal(ctx, r, err, &c.runner)
		h.writeError(ctx, w, err)

		return
	}

	if err = h.allowHandoff(r, c.runner.ID, claim, kind); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A canceled job gets no job proxy. Its launcher session can still open: the
	// launcher reports the end of the phase, and it gets no step and no
	// credential.
	//
	// Defense in depth: the proxy session service refuses the rules and the
	// credential of a canceled job too. This check stays so that no token for
	// them exists. It does not rely on that service.
	if kind == runner.SessionKindProxy && op.CancelRequested {
		h.recordHandoffRefusal(ctx, r, &runner.HandoffRefusal{
			Reason: runner.HandoffCanceled, Runner: c.runner.ID, Verified: true,
		}, c.runner.Namespace)
		h.writeError(ctx, w, fmt.Errorf("%w: a canceled job gets no job proxy", job.ErrCanceled))

		return
	}

	if kind == runner.SessionKindProxy {
		if err = h.checkProxyHandoff(r, c, claim); err != nil {
			h.writeError(ctx, w, err)

			return
		}
	}

	fence, err := h.fenceOf(r, c.runner.Namespace)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	secret, err := newSecret(runner.HandoffTokenPrefix)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	now := h.now()
	tok := handoffToken(kind, secret, claim, c.runner.ID, now)

	err = h.handoffs.IssueHandoffToken(ctx, tok, claim, fence,
		func(old runner.HandoffReplacement) []audit.Entry {
			return []audit.Entry{h.handoffReplacementEntry(r, &c.runner, &tok, old)}
		})
	if err != nil {
		h.handoffIssueFailed(ctx, r, err, &c.runner)
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, protocol.HandoffResponse{HandoffToken: secret, ExpiresAt: tok.ExpiresAt})
}

// handoffToken returns the token of the handoff of kind for claim of the
// runner, with the hash of secret, at the time now.
func handoffToken(
	kind runner.SessionKind, secret string, claim durable.Claim, runnerID string, now time.Time,
) runner.HandoffToken {
	sum := sha256.Sum256([]byte(secret))

	return runner.HandoffToken{
		SHA256:    hex.EncodeToString(sum[:]),
		Kind:      kind,
		Operation: string(claim.Operation),
		Token:     claim.Token,
		Runner:    runnerID,
		IssuedAt:  now,
		ExpiresAt: now.Add(runner.HandoffTokenTTL),
		UsedAt:    time.Time{},
	}
}

// renew renews a claim of the runner that has no job session yet. After the
// session opens, the answer says so and renews nothing.
func (h *Handler) renew(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	claim, op, err := h.liveClaim(r, &c.runner)
	if err != nil {
		h.writeError(ctx, w, h.refuseOtherClaim(r, actionRenewRefused, c.runner.ID, err))

		return
	}

	pool, err := h.pools.Pool(ctx, c.runner.Pool)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	fence, err := h.fenceOf(r, c.runner.Namespace)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	renewed, err := h.handoffs.RunnerRenew(ctx, claim, fence, pool.EffectiveLease(), h.now())

	switch {
	case errors.Is(err, runner.ErrSessionWaitPassed):
		// The store changed nothing. The claimer releases the claim with
		// its own rules, then the runner gets the claim-lost answer.
		if giveErr := h.giveBackPlain(r, &c.runner, claim); giveErr != nil {
			h.writeError(ctx, w, giveErr)

			return
		}

		h.writeError(ctx, w, err)
	case errors.Is(err, runner.ErrSessionOpen):
		h.writeJSON(ctx, w, http.StatusOK, protocol.RenewResponse{
			ExpiresAt: claim.ExpiresAt.UTC(), Lease: 0,
			Canceled: op.CancelRequested, SessionOpen: true,
		})
	case err != nil:
		h.writeError(ctx, w, err)
	default:
		h.writeJSON(ctx, w, http.StatusOK, protocol.RenewResponse{
			ExpiresAt: renewed.ExpiresAt.UTC(), Lease: protocol.FromStd(pool.EffectiveLease()),
			Canceled: op.CancelRequested, SessionOpen: false,
		})
	}
}

// releaseClaim gives back a claim of the runner whose launcher never opened a
// session. The operation then waits for the next claim.
func (h *Handler) releaseClaim(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	var req protocol.ReleaseRequest
	if len(c.body) > 0 {
		ignored, err := decodeBody(c.body, &req)
		if err != nil {
			h.refuseBody(r, "runner.claim.release.refused", c.runner.ID)
			h.writeError(ctx, w, err)

			return
		}

		h.noteRunner(ctx, c.runner.ID, ignored)
	}

	kind, err := checkRelease(&req)
	if err != nil {
		h.refuseBody(r, "runner.claim.release.refused", c.runner.ID)
		h.writeError(ctx, w, err)

		return
	}

	claim, _, err := h.liveClaim(r, &c.runner)
	if err != nil {
		h.writeError(ctx, w, h.refuseOtherClaim(r, actionReleaseRefused, c.runner.ID, err))

		return
	}

	jobID, relErr := h.giveBack(r, &c.runner, claim, kind.reason)
	if kind.recorded {
		h.finishRefusal(w, r, c, &refusalOutcome{req: &req, jobID: jobID, relErr: relErr})

		return
	}

	if relErr != nil {
		h.writeError(ctx, w, relErr)

		return
	}

	if appendErr := h.recordClaimRelease(r, &c.runner, claim, req.Reason); appendErr != nil {
		h.writeError(ctx, w, appendErr)

		return
	}

	// The log line holds no reason: the claim-released entry holds it.
	h.logger.InfoContext(ctx, "runner released a claim", slog.String("runner", c.runner.ID),
		slog.String("operation", string(claim.Operation)))
	w.WriteHeader(http.StatusNoContent)
}

// giveBack releases the claim of the runner through the claimer of the
// purpose of its pool, so the rules of the claimer decide what the release
// does to the operation: a phase after a started change fails, and a cancel
// ends the job. A claim with a job session is not released.
func (h *Handler) giveBack(
	r *http.Request, rn *runner.Runner, claim durable.Claim, reason job.ReleaseReason,
) (job.ID, error) {
	ctx := r.Context()

	rec, err := h.handoffs.LookupClaim(ctx, claim)
	if err != nil {
		return "", fmt.Errorf("look up claim: %w", err)
	}

	if rec.HasSession {
		return "", fmt.Errorf("%w: the claim has a job session", runner.ErrConflict)
	}

	pool, err := h.pools.Pool(ctx, rn.Pool)
	if err != nil {
		return "", fmt.Errorf("select pool: %w", err)
	}

	fence, fenceErr := h.fenceOf(r, rn.Namespace)
	if fenceErr != nil {
		return "", fenceErr
	}

	switch pool.Purpose {
	case runner.PurposeJobs:
		return h.releasePhase(ctx, &rec, claim, fence, reason)
	case runner.PurposeSweeps:
		return "", h.releaseSweep(ctx, claim, fence, reason)
	default:
		return "", fmt.Errorf("%w: unknown purpose %q", runner.ErrInvalid, pool.Purpose)
	}
}

// giveBackPlain releases the claim of the runner for no refusal.
func (h *Handler) giveBackPlain(r *http.Request, rn *runner.Runner, claim durable.Claim) error {
	_, err := h.giveBack(r, rn, claim, job.ReleaseGiveBack)

	return err
}

// releasePhase releases the claim of a job phase through the job claimer, and
// returns the ID of the job.
func (h *Handler) releasePhase(
	ctx context.Context, rec *runner.ClaimRecord, claim durable.Claim, fence namespace.Fence,
	reason job.ReleaseReason,
) (job.ID, error) {
	if h.claimer == nil {
		return "", runner.ErrNotFound
	}

	phase := job.PhaseClaim{Job: job.ID(rec.Job), Phase: rec.Phase, Claim: claim, Fence: fence}
	if err := h.claimer.Release(ctx, phase, reason); err != nil {
		return phase.Job, fmt.Errorf("release phase: %w", err)
	}

	return phase.Job, nil
}

// releaseSweep releases the claim of a sweep. A sweep claim has no step user
// and no launcher, so it has no refusal: a refusal reason gets runner.ErrInvalid.
func (h *Handler) releaseSweep(
	ctx context.Context, claim durable.Claim, fence namespace.Fence, reason job.ReleaseReason,
) error {
	if reason.Counts() {
		return fmt.Errorf("%w: a sweep claim has no refusal", runner.ErrInvalid)
	}

	if h.sweeps == nil {
		return runner.ErrNotFound
	}

	if err := h.sweeps.Release(ctx, claim, fence); err != nil {
		return fmt.Errorf("release sweep: %w", err)
	}

	return nil
}

// newSecret returns a secret that starts with prefix and holds 256 random
// bits as hex.
func newSecret(prefix string) (string, error) {
	var b [32]byte

	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}

	return prefix + hex.EncodeToString(b[:]), nil
}

// sha256Hex returns the hex SHA-256 of s.
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))

	return hex.EncodeToString(sum[:])
}

// phaseTimeLimit returns the time limit of the phase with the index phase of j, or zero for
// none. A phase that the job does not have gets none here: the session of the launcher
// refuses it.
func phaseTimeLimit(j *job.Job, phase int) time.Duration {
	if phase < 0 || phase >= len(j.Phases) {
		return 0
	}

	execution := j.Spec.Execution()

	return execution.Timeout(j.Phases[phase].Kind)
}
