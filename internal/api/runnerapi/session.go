package runnerapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// maxFinishMessage bounds the reason that a launcher gives for a failed
// phase. The job record keeps it, and the console shows it.
const maxFinishMessage = 2048

// maxSessionID bounds the subject of a proof of a job session, so that a
// forged header cannot make a long lookup.
const maxSessionID = 128

// checkHandoff authenticates the session exchange. The proof header is
// signed by the new session key, with the hex SHA-256 of the handoff token as
// its subject, and the body holds the signature of the session challenge by
// the same key. The server keeps the nonce of the proof, so a replayed
// exchange fails. A commit that fails after the nonce was written keeps the
// nonce: the launcher then signs a new proof with a new nonce for its next try.
//
// Each refusal writes one runner.session.refused entry with its own reason
// (refuseSession). The entry holds a reason code only.
//
// Defense in depth: OpenSession checks the token, its expiry and its claim in
// its own transaction. These checks stay so that a request without the new
// key never reaches the store, and so that a request that has the token but
// not the key never uses it.
func (h *Handler) checkHandoff(r *http.Request, rt Route, c *call) error {
	if err := h.checkRelease(r); err != nil {
		return h.refuseSession(r, sessionRefusedRelease, err)
	}

	body, err := readBody(r, maxProtocolBody)
	if err != nil {
		return h.refuseSession(r, sessionRefusedBody, err)
	}

	c.body = body

	req := protocol.SessionRequest{HandoffToken: "", PublicKey: nil, Proof: nil, Release: "", StepUser: nil}
	if c.handoffIgnored, err = decodeBody(c.body, &req); err != nil {
		return h.refuseSession(r, handoffRefusedBodyDecode, err)
	}

	now := h.now()

	key, reason, err := h.checkSessionRequest(&req, now)
	if err != nil {
		return h.refuseSession(r, reason, err)
	}

	if !ed25519.Verify(key.Public, runner.SessionChallenge(h.serverURL, req.HandoffToken, key), req.Proof) {
		challengeErr := fmt.Errorf("%w: the session challenge signature does not match the key", runner.ErrBadProof)

		return h.refuseSession(r, handoffRefusedChallenge, challengeErr)
	}

	proof, err := parseProof(r.Header.Get(protocol.HeaderProof))
	if err != nil {
		return h.refuseSession(r, sessionRefusedProofHeader, err)
	}

	subject := sha256Hex(req.HandoffToken)
	sum := sha256.Sum256(c.body)
	signed := runner.Signed{Method: r.Method, PathQuery: r.URL.RequestURI(), BodySHA256: sum[:]}

	if proof.Subject != subject || runner.CheckProof(key, proof, signed, now) != nil {
		return h.refuseSession(r, sessionRefusedProofKey, errProofRefused)
	}

	if tokenErr := h.checkHandoffToken(r, rt, subject, now); tokenErr != nil {
		return tokenErr
	}

	markVerified(r.Context())

	if err = h.handoffs.UseNonce(r.Context(), subject, proof.Nonce, runner.NonceExpiry(proof)); err != nil {
		return h.refuseSession(r, handoffNonceReason(err), fmt.Errorf("keep nonce: %w", err))
	}

	c.handoff = req

	return nil
}

// handoffNonceReason names the reason for a denied session exchange.
func handoffNonceReason(err error) string {
	switch {
	case errors.Is(err, runner.ErrReplay):
		return handoffRefusedNonce
	case errors.Is(err, runner.ErrProofStale):
		return handoffRefusedStale
	default:
		return sessionRefusedStore
	}
}

// checkHandoffToken checks that the handoff token with the hash subject may
// open a session of the kind of the route at now, and changes nothing.
//
// Only a handoff token that may open a session keeps a nonce row. The proof
// proves possession of the new key, not of the token, so any caller can pass
// the checks above with a made-up token. Without this check, one request
// would write one row until its nonce expires. An unknown, used, expired or
// lost token is refused here, with the entry that OpenSession would write.
//
// Defense in depth: OpenSession checks the token again when it opens the
// session. This check does not rely on that one, and that one does not rely
// on this one.
func (h *Handler) checkHandoffToken(r *http.Request, rt Route, subject string, now time.Time) error {
	kind := runner.SessionKindLauncher
	if rt.Scope == ScopeProxyHandoffToken {
		kind = runner.SessionKindProxy
	}

	if err := h.handoffCheck.CheckHandoffToken(r.Context(), subject, kind, now); err != nil {
		h.recordUnverifiedHandoffRefusal(r.Context(), r, err)

		// A launcher handoff token is unknown to a proxy session. The answer is
		// the one of a token that does not authenticate this path, as the
		// exchange of the proxy session answers it.
		if kind == runner.SessionKindProxy && errors.Is(err, runner.ErrNotFound) {
			return errProofRefused
		}

		return fmt.Errorf("check handoff token: %w", err)
	}

	return nil
}

// checkSessionRequest checks the fields of a session exchange and returns the
// new session key: the handoff token has the form of one, the key is an
// Ed25519 key, and the release of the launcher is inside the skew. On an error
// it returns the audit reason of the refusal.
func (h *Handler) checkSessionRequest(req *protocol.SessionRequest, now time.Time) (runner.Key, string, error) {
	var none runner.Key

	if !strings.HasPrefix(req.HandoffToken, runner.HandoffTokenPrefix) || len(req.HandoffToken) > maxSessionID {
		return none, handoffRefusedTokenForm, fmt.Errorf("%w: the handoff token is not a handoff token",
			runner.ErrInvalid)
	}

	key := runner.Key{Public: req.PublicKey, CreatedAt: now}
	if err := key.Validate(); err != nil {
		return none, handoffRefusedKey, err
	}

	if _, err := h.clientRelease("launcher release", req.Release); err != nil {
		return none, handoffRefusedLauncherRelease, err
	}

	return key, "", nil
}

// checkSession checks the release, reads the body, and checks the proof of
// the key of a job session. A log chunk is the one upload: its proof signs the
// value of the header Dustpan-Content-SHA256 as the hash of the body, and the
// handler compares it with the hash of the bytes that it got.
//
// The store answers an unknown session with the same refusal as a proof that
// does not verify. A session whose claim is lost or whose runner is retired
// has no key to check against, so it gets its own answer: a session ID is a
// random value that no one else holds, and the launcher must learn that it
// stops.
func (h *Handler) checkSession(r *http.Request, rt Route, c *call) error {
	sum, err := h.signedHash(r, rt, c)
	if err != nil {
		return err
	}

	proof, err := parseProof(r.Header.Get(protocol.HeaderProof))
	if err != nil {
		h.recordPreProofEndRefusal(r, rt, endRefusedBadProofHeader, "")

		return h.refuseSession(r, sessionRefusedProofHeader, err)
	}

	// Defense in depth: the session lookup refuses an unknown subject too, and
	// parseProof refuses an empty sub= field too; this check stays so that a new
	// caller of checkSession cannot skip the bound. It does not rely on parseProof
	// or on the lookup. The entry of the refusal has no session hash, because the
	// subject is not inside the bounds.
	if proof.Subject == "" || len(proof.Subject) > maxSessionID {
		h.recordPreProofEndRefusal(r, rt, endRefusedSubjectBound, "")

		return h.refuseSession(r, sessionRefusedProofHeader, errProofRefused)
	}

	sess, late, err := h.lookupSession(r.Context(), rt, proof.Subject)
	if err != nil {
		return h.refuseLookup(r, rt, lateProof{body: c.body, sum: sum, proof: proof}, err)
	}

	signed := signedSessionRequest(r, sum)
	if err = runner.CheckProof(sess.Key, proof, signed, h.now()); err != nil {
		// The proof did not verify, so the subject is not authenticated. The
		// entry names no runner and lands in the installation scope.
		h.recordPreProofEndRefusal(r, rt, endRefusedBadProof, proof.Subject)

		return h.refuseSession(r, sessionRefusedProofKey, errProofRefused)
	}

	markVerified(r.Context())

	// The proof came first, so a caller without the key learns nothing about
	// the kind of the session. A launcher session never reaches a path of the
	// job proxy, and a proxy session never reaches a path of the launcher. A
	// scope with no kind passes no session (fail closed).
	if want, ok := sessionKindOf(rt.Scope); !ok || sess.Kind != want {
		h.recordWrongKind(r, rt, &sess)

		return errWrongSessionKind
	}

	if !h.sessionRate.allow(sess.ID, h.now()) {
		return h.refuseRate(r, sess.Runner, actionSessionRefused)
	}

	c.session, c.late, c.proof, c.contentSHA256 = sess, late, proof, sum

	return nil
}

// refuseLookup returns the refusal of a request whose session lookup failed
// with err, and writes its entry.
func (h *Handler) refuseLookup(r *http.Request, rt Route, in lateProof, err error) error {
	if errors.Is(err, runner.ErrNotFound) {
		h.recordPreProofEndRefusal(r, rt, endRefusedUnknownSession, in.proof.Subject)

		return h.refuseSession(r, sessionRefusedUnknown, errProofRefused)
	}

	late := h.lateReport(r, rt, in, err)
	if errors.Is(late, namespace.ErrUnavailable) {
		// The store was lost after the lookup, so the refusal has the entries of a
		// lookup that failed.
		err = late
	} else if late != nil {
		return late
	}

	h.recordSessionRefusal(r, rt, in.proof.Subject, err)

	return h.refuseSession(r, sessionStoreReason(err), fmt.Errorf("select job session: %w", err))
}

// lookupSession returns the session id. For the records of a job proxy, and for no other
// route, it also returns a proxy session whose claim ended its operation: the last
// records come after the call that ends the phase. The late session is nil for a session
// with a live claim.
func (h *Handler) lookupSession(
	ctx context.Context, rt Route, id string,
) (runner.Session, *runner.LateSession, error) {
	sess, err := h.handoffs.Session(ctx, id)
	if err == nil {
		return sess, nil, nil
	}

	if rt.Path == protocol.PathSessionUnstoredState && errors.Is(err, runner.ErrClaimLost) {
		ended, endedErr := h.handoffs.EndedSession(ctx, id)
		if endedErr != nil {
			return runner.Session{}, nil, fmt.Errorf("look up the session of an ended claim: %w", endedErr)
		}
		if ended.Kind != runner.SessionKindLauncher {
			return runner.Session{}, nil, errWrongRecoverySessionKind
		}

		sess := runner.Session{
			ID: ended.ID, Kind: ended.Kind, Operation: string(ended.Claim.Operation), Token: ended.Claim.Token,
			Runner: ended.Claim.Owner, Key: ended.Key, CreatedAt: time.Time{}, StepUser: nil,
		}
		late := &runner.LateSession{Session: sess, Job: ended.Job, Phase: -1}

		return sess, late, nil
	}

	if rt.Path != protocol.PathProxyRecords || !errors.Is(err, runner.ErrClaimLost) {
		return runner.Session{}, nil, fmt.Errorf("look up the session: %w", err)
	}

	late, err := h.handoffs.LateProxySession(ctx, id)
	if err != nil {
		return runner.Session{}, nil, fmt.Errorf("look up the session of an ended claim: %w", err)
	}

	return late.Session, &late, nil
}

// recordSessionRefusal records a refusal of the session layer before the proof
// check. No proof authenticated the request, so a credentials request writes a
// log record, and an exit report writes an unverified entry that the denial
// limiter bounds. The refusal stands in each case. An error of the lookup that
// is not a lost claim or a retired runner is a failure of the server and has
// the reason unavailable.
func (h *Handler) recordSessionRefusal(r *http.Request, rt Route, sessionID string, err error) {
	if rt.Path == protocol.PathSessionCredentials {
		h.logCredentialsSessionRefusal(r.Context(), sessionID, err)

		return
	}

	h.recordPreProofEndRefusal(r, rt, lookupRefusalReason(err), sessionID)
}

// lookupRefusalReason returns the audit reason of err, an error of the session
// lookup that is not an unknown session.
func lookupRefusalReason(err error) string {
	if errors.Is(err, runner.ErrClaimLost) {
		return endRefusedClaimLost
	}

	if errors.Is(err, runner.ErrRetired) {
		return endRefusedRetired
	}

	return endRefusedUnavailable
}

// recordPreProofEndRefusal writes the unverified entry of a refusal of the
// step-end route before the proof check, or at it. Another route writes
// nothing here. sessionID is empty when no subject is parsed and inside the
// bounds.
func (h *Handler) recordPreProofEndRefusal(r *http.Request, rt Route, why, sessionID string) {
	if rt.Path != protocol.PathSessionStepEnd {
		return
	}

	h.recordUnverifiedEndRefusal(r.Context(), r, clientip.String(r), why, sessionID)
}

// signedHash checks the release and returns the hash that the proof of a
// session request signs: the hash of the JSON body, which it reads, or for an
// upload the value of the header, which leaves the body to the handler.
func (h *Handler) signedHash(r *http.Request, rt Route, c *call) ([]byte, error) {
	if isUpload(rt.Path) {
		if err := h.checkRelease(r); err != nil {
			return nil, h.refuseSession(r, sessionRefusedRelease, err)
		}

		sum, err := contentHash(r)
		if err != nil {
			return nil, h.refuseSession(r, sessionRefusedHashHeader, err)
		}

		return sum, nil
	}

	// The release check and the read of the body are the two steps of
	// checkProtocol, split so that the step-end route audits each refusal. The
	// other routes that share checkProtocol keep it. Each refusal writes the
	// entry of the step-end route and then the entry of the shared session check.
	if err := h.checkRelease(r); err != nil {
		h.recordPreProofEndRefusal(r, rt, endRefusedRelease, "")

		return nil, h.refuseSession(r, sessionRefusedRelease, err)
	}

	body, err := readBody(r, maxProtocolBody)
	if err != nil {
		why := endRefusedBodyTooLarge

		if _, unreadable := errors.AsType[bodyUnreadableError](err); unreadable {
			why = endRefusedBodyUnreadable
		}

		h.recordPreProofEndRefusal(r, rt, why, "")

		return nil, h.refuseSession(r, sessionRefusedBody, err)
	}

	c.body = body

	digest := sha256.Sum256(c.body)

	return digest[:], nil
}

// contentHash returns the SHA-256 of the body of an upload, from its header.
func contentHash(r *http.Request) ([]byte, error) {
	raw := r.Header.Get(protocol.HeaderContentSHA256)

	// Without the header the proof has no signed hash, so it cannot verify: it
	// is bad-proof, as for a proof that does not match the body. A header that
	// is present but is no hash stays invalid.
	if raw == "" {
		return nil, fmt.Errorf("%w: the request has no %s header", runner.ErrBadProof, protocol.HeaderContentSHA256)
	}

	sum, err := hex.DecodeString(raw)
	if err != nil || len(sum) != sha256.Size {
		return nil, fmt.Errorf("%w: the %s header is not a SHA-256 in hex", runner.ErrInvalid,
			protocol.HeaderContentSHA256)
	}

	return sum, nil
}

// actionSessionRefused is the action of the audit entry of a refusal of the
// shared session check of a session route, and of a refusal of the session
// exchange before the store call.
const actionSessionRefused identity.Action = "runner.session.refused"

// The reasons of the audit entry of a refusal of the shared session check of a
// session route and of the session exchange.
const (
	sessionRefusedRelease     = "release"
	sessionRefusedBody        = "body"
	sessionRefusedHashHeader  = "hash-header"
	sessionRefusedProofHeader = "proof-header"
	sessionRefusedProofKey    = "proof-key"
	sessionRefusedUnknown     = "session-unknown"
	sessionRefusedExpired     = "session-expired"
	sessionRefusedRetired     = "session-retired"
	sessionRefusedStore       = "session-store"
)

// The reasons of the audit entry of a refusal of the session exchange, in
// addition to the reasons above. A reason is a code: no entry holds the token,
// the key, the proof or the text of an error.
const (
	handoffRefusedBodyDecode      = "body-decode"
	handoffRefusedTokenForm       = "token-form"
	handoffRefusedKey             = "key"
	handoffRefusedLauncherRelease = "launcher-release"
	handoffRefusedChallenge       = "challenge"
	handoffRefusedNonce           = "nonce-replay"
	handoffRefusedStale           = "proof-stale"
)

// sessionStoreReason returns the reason of a refusal that the session store
// gave for a session.
func sessionStoreReason(err error) string {
	switch {
	case errors.Is(err, runner.ErrClaimLost):
		return sessionRefusedExpired
	case errors.Is(err, runner.ErrRetired):
		return sessionRefusedRetired
	default:
		return sessionRefusedStore
	}
}

// refuseSession writes the denial entry of a refusal of the shared session
// check of a session route, or of the session exchange, and returns err
// unchanged. A refusal with a server status writes an entry too. The check
// names no runner and no claim: the proof is not verified when it refuses, so
// the entry lands in the installation scope with the unverified subject.
//
// The limit of the entries is per key. All refusals here have the same subject
// and the same action, so the key holds the reason code and the client address:
// a flood of one reason from one client does not hide a refusal of another
// reason, or of another client, in the same window. The code is one of the fixed
// reasons of this file.
//
// Defense in depth: the handler answers the same refusal; this entry stays so
// that each refusal of the check is audited, whichever layer makes it.
func (h *Handler) refuseSession(r *http.Request, reason string, err error) error {
	p := identity.Principal{
		Subject: unverifiedSubject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}

	h.refusals.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: actionSessionRefused, Object: identity.ServerObject(),
		Reason:       "session check refused: reason " + reason,
		ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reason, ByClient: true})

	return err
}

// sessionPhase is the phase that a job session works on, with what a write
// needs: the claim with the fence of its namespace, the operation and the
// pool of the runner.
type sessionPhase struct {
	claim job.PhaseClaim
	op    durable.Operation
	pool  runner.Pool
	// sweep is true for the claim of a sweep, which has no job.
	sweep bool
}

// phaseOf returns the phase of the session of c. It returns
// runner.ErrClaimLost when the operation is not running with the owner and
// the token of the session. The store of the write checks the claim and the
// fence again in its own transaction.
func (h *Handler) phaseOf(r *http.Request, sess *runner.Session) (sessionPhase, error) {
	var none sessionPhase

	if h.operations == nil {
		return none, fmt.Errorf("%w: this server has no durable operations", runner.ErrNotFound)
	}

	ctx := r.Context()

	op, err := h.operations.Get(ctx, durable.ID(sess.Operation))
	if errors.Is(err, durable.ErrNotFound) {
		return none, h.lostPhase(ctx, sess.ID)
	}

	if err != nil {
		return none, fmt.Errorf("get operation: %w", err)
	}

	if op.State != durable.StateRunning || op.Claim.Owner != sess.Runner || op.Claim.Token != sess.Token {
		return none, h.lostPhase(ctx, sess.ID)
	}

	rn, err := h.members.Runner(ctx, sess.Runner)
	if err != nil {
		return none, fmt.Errorf("select runner: %w", err)
	}

	pool, err := h.pools.Pool(ctx, rn.Pool)
	if err != nil {
		return none, fmt.Errorf("select pool: %w", err)
	}

	rec, err := h.handoffs.LookupClaim(ctx, op.Claim)
	if err != nil {
		return none, fmt.Errorf("look up claim: %w", err)
	}

	// Defense in depth: the store refuses each write to a job that a restore
	// ended or removed too. This check stays so that such a claim also gets no
	// more time, no secret and no source, and so that the refusal names the
	// restore. It does not rely on the cancel of the operation, which keeps a
	// running operation until its holder stops.
	if lateErr := h.afterRestore(ctx, rec.Job); lateErr != nil {
		return none, lateErr
	}

	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		return none, err
	}

	return sessionPhase{
		claim: job.PhaseClaim{Job: job.ID(rec.Job), Phase: rec.Phase, Claim: op.Claim, Fence: fence},
		op:    op, pool: pool, sweep: rec.Job == "",
	}, nil
}

// jobPhaseOf is phaseOf for a route that writes the record of a job phase. A
// session of a sweep writes no step, log or finish.
func (h *Handler) jobPhaseOf(r *http.Request, c *call) (sessionPhase, error) {
	// Fail closed: a handler with no recorder or no job reader records nothing
	// and checks nothing, so it answers before it reads the claim.
	//
	// Defense in depth: NewHandler refuses a recorder without a job reader.
	// This check stays so that a handler built another way never records a
	// step without the reader.
	if h.recorder == nil || h.jobs == nil {
		return sessionPhase{}, fmt.Errorf("%w: this server records no steps", runner.ErrNotFound)
	}

	sp, err := h.phaseOf(r, &c.session)
	if err != nil {
		return sessionPhase{}, err
	}

	if sp.sweep {
		return sessionPhase{}, fmt.Errorf("%w: the claim of a sweep has no steps, logs or finish", runner.ErrInvalid)
	}

	if applyErr := h.checkApplyPhase(r, &sp, c.session.Runner); applyErr != nil {
		return sessionPhase{}, applyErr
	}

	return sp, nil
}

// checkApplyPhase checks the phase of sp for a step, a log or a finish: its
// index must name a phase of the job, and an apply phase needs the accepted
// claim of its job, so that a stale runner that lost its claim accepts no
// state. The check reads the job of the phase, as the assignment does.
//
// Defense in depth: the job layer in pkg/job denies the record and the end of
// an apply phase without an accepted claim too. This check does not rely on it.
func (h *Handler) checkApplyPhase(r *http.Request, sp *sessionPhase, runnerID string) error {
	j, err := h.jobs.Get(r.Context(), sp.claim.Job)
	if err != nil {
		return fmt.Errorf("get job: %w", err)
	}

	if sp.claim.Phase < 0 || sp.claim.Phase >= len(j.Phases) {
		return fmt.Errorf("%w: job %s has no phase %d", runner.ErrInvalid, j.ID, sp.claim.Phase)
	}

	if j.Phases[sp.claim.Phase].Kind == job.PhaseApply {
		return h.applyClaimAudited(r, &j, sp.claim.Phase, runnerID)
	}

	return nil
}

// applyClaimAudited runs applyClaim and writes the audit entry of a denial,
// with the outcome denied, in the same call. An append that fails is logged and
// counted by the recorder of refusals, and the denial stays a denial. An error
// that is not a denial (a store that does not answer) writes no entry.
func (h *Handler) applyClaimAudited(r *http.Request, j *job.Job, phase int, runnerID string) error {
	err := h.applyClaim(r.Context(), j)
	if err == nil {
		return nil
	}

	code, state, blocker := protocol.ErrorClaimRequired, claimStateNone, claimStateNone

	if overlap, ok := errors.AsType[*workspace.OverlapError](err); ok {
		code, state, blocker = protocol.ErrorClaimOverlap, string(workspace.ClaimRefused), overlap.Blocker
	} else if !errors.Is(err, workspace.ErrClaimRequired) {
		return err
	}

	reason := fmt.Sprintf("apply denied: code %s; job %s; phase %d; claim state %s; blocker claim %s",
		code, j.ID, phase, state, blocker)

	p := identity.Principal{
		Subject: runnerID, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: string(j.ID),
	}

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: job.ActionRunnerClaim, Object: j.Spec.Unit, Reason: reason, ReasonWithin: nil, Window: 0,
	})

	return err
}

// applyClaim checks the accepted claim of an apply phase. The rule is by
// tool, and it fails closed:
//   - OpenTofu: the job needs an accepted claim on its workspace. A server
//     with no claim registry cannot check it, so it denies the apply.
//   - Pulumi: a stack has no workspace claim, so the apply needs none. This
//     is a code rule.
//   - Any other tool: the apply is denied.
//
// Defense in depth: the job layer in pkg/job (requireApplyClaim through the
// ApplyClaimGate port) denies the record and the end of an apply phase
// without an accepted claim too. This session denial does not rely on it:
// it denies the apply start even when the job guard is removed.
func (h *Handler) applyClaim(ctx context.Context, j *job.Job) error {
	switch tool := j.Spec.Unit.Tool(); tool {
	case "opentofu":
		if h.claims == nil {
			return fmt.Errorf("%w: this server has no claim registry", workspace.ErrClaimRequired)
		}

		return h.claims.ApplyClaim(ctx, workspace.ID(j.Spec.Unit.UnitID()), string(j.ID), j.NewestPlanID())
	case "pulumi":
		return nil
	default:
		return fmt.Errorf("%w: the tool %q has no apply claim rule", workspace.ErrClaimRequired, tool)
	}
}

// openSession exchanges the handoff token for a job session and answers the
// assignment. The checks of the token, the claim and the session wait limit
// are those of OpenSession, in its transaction.
func (h *Handler) openSession(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	// Nothing is used until the server can answer the assignment.
	if h.operations == nil || h.jobs == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this server runs no job phases", runner.ErrNotFound))

		return
	}

	// The strict tokenizer reads the step user after the proof and the nonce,
	// and before the token is used. A refusal has one fixed reason.
	stepUser, hasStep, err := h.checkStepUser(r, c)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	var step *runner.StepUser
	if hasStep {
		step = &stepUser
	}

	now := h.now()
	key := runner.Key{Public: c.handoff.PublicKey, CreatedAt: now}
	sum := sha256Hex(c.handoff.HandoffToken)
	sess, err := h.handoffs.OpenSession(
		ctx,
		sum,
		runner.SessionOpen{Kind: runner.SessionKindLauncher, Key: key, StepUser: step},
		now,
	)
	if err != nil {
		// The request names no runner before the session opens, so the entry
		// holds no claimed runner ID and the installation scope.
		h.recordUnverifiedHandoffRefusal(ctx, r, err)
		h.writeError(ctx, w, err)

		return
	}

	h.noteRunner(ctx, sess.Runner, c.handoffIgnored)

	resp, err := h.sessionResponse(r, &sess)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.recordStepUser(r, &sess); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.logger.InfoContext(ctx, "launcher opened a job session", slog.String("session", sess.ID),
		slog.String("operation", sess.Operation), slog.String("runner", sess.Runner))
	h.writeJSON(ctx, w, http.StatusOK, resp)
}

// checkStepUser reads the raw stepUser of the exchange. It returns nil for no
// step user. A value that the tokenizer refuses gives 400 with error code
// invalid, and one runner.session.refused entry with the fixed reason of the
// tokenizer. The entry never holds the raw text.
//
// Defense in depth: the launcher checks its own step user at its start, and the
// store refuses a row that is not a step user; this check stays so that a
// launcher of another release cannot open a session for user 0 or for a value
// that only some readers of JSON accept.
func (h *Handler) checkStepUser(r *http.Request, c *call) (runner.StepUser, bool, error) {
	// A key that is not exactly stepUser, or that comes twice, is refused, so
	// that no reader of the body sees another value than this one.
	//
	// Defense in depth: decodeBody refuses a duplicate key, a key in another
	// letter case and trailing data too. This check stays so that a body that
	// reaches here through another decoder cannot carry a second step user.
	if why := topLevelKeyReason(c.body, "stepUser"); why != runner.StepUserOK {
		err := fmt.Errorf("%w: the step user key is not valid: %s", runner.ErrInvalid, why)

		return runner.StepUser{UID: 0, GID: 0}, false, h.refuseSession(r, string(why), err)
	}

	if len(c.handoff.StepUser) == 0 {
		return runner.StepUser{UID: 0, GID: 0}, false, nil
	}

	u, why := runner.ParseStepUser(c.handoff.StepUser)
	if why != runner.StepUserOK {
		err := fmt.Errorf("%w: the step user is not valid: %s", runner.ErrInvalid, why)

		return runner.StepUser{UID: 0, GID: 0}, false, h.refuseSession(r, string(why), err)
	}

	return u, true, nil
}

// topLevelKeyReason checks the keys of the top-level object of body for the
// key name: a key that is equal to name in letter case only is unknown, and a
// key that comes twice is a duplicate. For a body that has the key, data after
// the first JSON value is refused, so that no other reader of the body sees
// another object than the decoder did. It returns StepUserOK for a body with at
// most one exact key and no other value after it.
func topLevelKeyReason(body []byte, name string) runner.StepUserReason {
	dec := json.NewDecoder(bytes.NewReader(body))

	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return runner.StepUserOK
	}

	seen, reason := countKey(dec, name)
	if reason != runner.StepUserOK {
		return reason
	}

	if seen > 1 {
		return runner.ReasonStepUserKeyDuplicate
	}

	if seen == 1 && trailingData(dec) {
		return runner.ReasonStepUserType
	}

	return runner.StepUserOK
}

// countKey reads the keys of the open object. It returns how many times name
// came, or the reason for a key that differs from name in letter case only. A
// body that does not read is not its concern: the decoder refused it.
func countKey(dec *json.Decoder, name string) (int, runner.StepUserReason) {
	seen := 0

	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return 0, runner.StepUserOK
		}

		if key, isString := tok.(string); isString {
			if key == name {
				seen++
			} else if strings.EqualFold(key, name) {
				return 0, runner.ReasonStepUserKeyUnknown
			}
		}

		var skip json.RawMessage
		if err = dec.Decode(&skip); err != nil {
			return 0, runner.StepUserOK
		}
	}

	return seen, runner.StepUserOK
}

// trailingData reports whether the decoder has data after the closing brace of
// the object.
func trailingData(dec *json.Decoder) bool {
	if _, err := dec.Token(); err != nil {
		return false
	}

	_, err := dec.Token()

	return !errors.Is(err, io.EOF)
}

// actionPhaseStepUser is the action of the audit entry of a phase that runs
// its steps as a step user.
const actionPhaseStepUser identity.Action = "runner.phase.step-user"

// recordStepUser appends the entry runner.phase.step-user for a session with a
// step user: the session, the user and the group. It appends nothing for a
// session with none. A failed append fails the exchange: no phase runs its
// steps as a user with no record of it.
func (h *Handler) recordStepUser(r *http.Request, sess *runner.Session) error {
	if sess.StepUser == nil {
		return nil
	}

	ctx := r.Context()

	rn, err := h.members.Runner(ctx, sess.Runner)
	if err != nil {
		return fmt.Errorf("select runner: %w", err)
	}

	fence, err := h.fenceOf(r, rn.Namespace)
	if err != nil {
		return err
	}

	rule := runner.AuditRule{Action: actionPhaseStepUser, Kind: audit.KindChange}
	e := h.entry(r, rn.Namespace, sess.ID, rule, h.now())
	e.Changes = []audit.Change{
		{
			Key:         "uid",
			Old:         nil,
			New:         strconv.FormatUint(uint64(sess.StepUser.UID), decimalBase),
			Layer:       "",
			TakesEffect: "",
		},
		{
			Key:         "gid",
			Old:         nil,
			New:         strconv.FormatUint(uint64(sess.StepUser.GID), decimalBase),
			Layer:       "",
			TakesEffect: "",
		},
	}

	if _, err = h.audit.Append(ctx, fence, e); err != nil {
		return fmt.Errorf("append entry: %w", err)
	}

	return nil
}

// decimalBase is the base of the numbers in an audit change.
const decimalBase = 10

// sweepResponse returns the answer to the exchange of a sweep session. Its assignment has
// the sweep ID but no job, phase, unit or tool.
func (h *Handler) sweepResponse(sess *runner.Session, sp *sessionPhase) protocol.SessionResponse {
	return protocol.SessionResponse{
		Session:           sess.ID,
		ExpiresAt:         sp.claim.Claim.ExpiresAt.UTC(),
		Lease:             protocol.FromStd(sp.pool.EffectiveLease()),
		AssignmentVersion: sp.op.Version,
		Assignment: protocol.Assignment{
			Namespace:      sp.pool.Namespace.String(),
			Unit:           "",
			Tool:           "",
			Job:            "",
			Phase:          "",
			Sweep:          sp.op.Key, // The operation key is the sweep ID
			ServerURL:      h.serverURL,
			Source:         nil,
			FileSet:        nil,
			Variables:      false,
			Steps:          nil,
			TimeLimit:      0,
			Plan:           nil,
			GitCredentials: gitModeOf(sp.pool.GitCredentials),
			GitHelper:      sp.pool.GitCredentials.Helper,
			Profile:        "",
			Profiles:       nil,
		},
	}
}

// assignedFiles returns the file metadata for the claimed job.
func assignedFiles(files *job.FileSet) *protocol.FileSet {
	if files == nil {
		return nil
	}

	return &protocol.FileSet{
		Digest: files.Digest, ManifestSize: files.ManifestSize, TarSize: files.TarSize,
		Limits: protocol.FileSetLimits(files.Limits),
	}
}

// sessionResponse returns the answer to the exchange: the session, its lease
// and the assignment of the phase.
func (h *Handler) sessionResponse(r *http.Request, sess *runner.Session) (protocol.SessionResponse, error) {
	var none protocol.SessionResponse

	ctx := r.Context()

	sp, err := h.phaseOf(r, sess)
	if err != nil {
		return none, err
	}

	if sp.sweep {
		return h.sweepResponse(sess, &sp), nil
	}

	j, err := h.jobs.Get(ctx, sp.claim.Job)
	if err != nil {
		return none, fmt.Errorf("get job: %w", err)
	}

	if sp.claim.Phase < 0 || sp.claim.Phase >= len(j.Phases) {
		return none, fmt.Errorf("%w: job %s has no phase %d", runner.ErrInvalid, j.ID, sp.claim.Phase)
	}

	kind := j.Phases[sp.claim.Phase].Kind
	if assignmentErr := checkSessionAssignment(&j.Spec, kind, sp.op.Version); assignmentErr != nil {
		return none, assignmentErr
	}
	files, names := j.Spec.RunInputs()
	unit := j.Spec.Unit

	if kind == job.PhaseApply {
		if claimErr := h.applyClaimAudited(r, &j, sp.claim.Phase, sess.Runner); claimErr != nil {
			return none, claimErr
		}
	}

	var code *protocol.Source
	if j.Spec.Location.Revision != "" {
		code = h.assignedSource(ctx, sp.claim.Fence.Namespace, &j)
	}

	resp := protocol.SessionResponse{
		Session: sess.ID, ExpiresAt: sp.claim.Claim.ExpiresAt.UTC(), Lease: protocol.FromStd(sp.pool.EffectiveLease()),
		AssignmentVersion: sp.op.Version,
		Assignment: protocol.Assignment{
			Namespace: unit.Namespace().String(), Unit: unit.String(), Tool: unit.Tool(), Job: string(j.ID),
			Phase: string(kind), Sweep: "", ServerURL: h.serverURL, Source: code,
			FileSet: assignedFiles(files), Variables: len(names) != 0,
			Steps: countAfterDestroy(stepsOf(j.Spec.Steps, kind, j.Phases, sp.claim.Phase), j.Spec.Operation, kind),
			Plan:  nil, GitCredentials: gitModeOf(sp.pool.GitCredentials),
			TimeLimit: protocol.FromStd(phaseTimeLimit(&j, sp.claim.Phase)),
			GitHelper: sp.pool.GitCredentials.Helper, Profile: "", Profiles: assignmentProfiles(j.Spec.Profiles),
		},
	}

	markValueSteps(&resp.Assignment)

	if err := h.checkAssignment(r, &j, &sp, sess, &resp.Assignment); err != nil {
		return none, err
	}
	return resp, nil
}

// checkAssignment adds the stored plan when the phase applies one and
// checks the claim before the server returns the run inputs.
func (h *Handler) checkAssignment(
	r *http.Request, j *job.Job, sp *sessionPhase, sess *runner.Session, a *protocol.Assignment,
) error {
	if err := h.fillPlan(r, j, sp, sess, a); err != nil {
		return err
	}
	if a.FileSet == nil && !a.Variables {
		return nil
	}

	// Defense in depth: the version check does not bind the job to this
	// session. Use the same binding as a stored plan, even when the phase
	// has no plan to apply.
	err := checkPlanBinding(j, sp, sess.Operation)
	if err == nil {
		phase := &j.Phases[sp.claim.Phase]
		switch {
		case j.Current != sp.claim.Phase || phase.Executor != sess.Runner || j.Spec.Pool != sp.pool.ID:
			err = runner.ErrClaimLost
		case j.State != job.StateRunning && j.State != job.StateCanceling:
			err = runner.ErrClaimLost
		default:
			// A claim can expire during the job read. Check the session again
			// on the database clock, independently of the handoff exchange.
			_, err = h.handoffs.Session(r.Context(), sess.ID)
		}
	}
	if err != nil {
		reason := fmt.Sprintf("inputs refused: reason %s; phase %d", lookupRefusalReason(err), sp.claim.Phase)
		h.recordAssignmentRefusal(r, sp, sess.Runner, reason)
		return fmt.Errorf("check the session of the job inputs: %w", err)
	}
	return nil
}

// gitModeOf returns the git credential mode of g with its default made
// visible: an unset mode is none.
func gitModeOf(g runner.GitCredentials) string {
	if g.Mode == "" {
		return string(runner.GitCredentialsNone)
	}

	return string(g.Mode)
}

// stepsOf returns the steps of the phase kind, in the wire form of the
// assignment. The assignment holds no secret: a step has an argument list and
// variables that are not secret (job.Step.Env).
func stepsOf(steps []job.Step, kind job.PhaseKind, phases []job.Phase, current int) []protocol.Step {
	out := make([]protocol.Step, 0, len(steps))

	for i := range steps {
		s := &steps[i]
		if s.Phase != kind {
			continue
		}

		outputs := make([]protocol.Output, 0, len(s.Outputs))
		for _, o := range s.Outputs {
			outputs = append(outputs, protocol.Output{
				Kind: string(
					o.Kind,
				),
				Path:           o.Path(),
				Args:           o.Args(),
				StandardOutput: o.FromStep(),
				Needed:         outputNeeded(o.Kind, phases, current),
			})
		}

		out = append(out, protocol.Step{
			Name: s.Name, Role: string(s.Role), Args: s.Args, Env: s.Env, Dir: s.Dir,
			Timeout: protocol.FromStd(s.Timeout), AllowFailure: s.AllowFailure, ChangesResources: s.ChangesResources,
			CountResources: false, Outputs: outputs, TakesValues: false,
		})
	}

	return out
}

// countAfterDestroy marks the step after which the launcher counts the resources that a
// destroy left: the last tool step of the apply phase that changes resources, because the
// tool has its credentials there. Each other operation and phase has no such step.
func countAfterDestroy(steps []protocol.Step, op job.Operation, kind job.PhaseKind) []protocol.Step {
	if op != job.OperationDestroy || kind != job.PhaseApply {
		return steps
	}

	for i := len(steps) - 1; i >= 0; i-- {
		if s := &steps[i]; s.ChangesResources && s.Role == string(job.RoleTool) {
			s.CountResources = true

			break
		}
	}

	return steps
}

// outputNeeded reports whether a later phase of the job reads an output of
// kind k: a plan-apply output is read by a later apply phase, and no other
// output has a reader.
func outputNeeded(k job.OutputKind, phases []job.Phase, current int) bool {
	if k != job.OutputPlanApply {
		return false
	}

	for i := current + 1; i < len(phases); i++ {
		if phases[i].Kind == job.PhaseApply {
			return true
		}
	}

	return false
}

// sessionRenew renews the claim of the session by the lease of the pool, also
// during a cancel (runner.SessionStore.SessionRenew): the launcher stops its
// step with the grace period, and its last log chunks and its finish need the
// claim. A renewal during a cancel answers canceled.
func (h *Handler) sessionRenew(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	sp, err := h.phaseOf(r, &c.session)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	renewed, err := h.handoffs.SessionRenew(ctx, c.session.ID, sp.claim.Fence, sp.pool.EffectiveLease())
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, protocol.RenewResponse{
		ExpiresAt: renewed.ExpiresAt.UTC(), Lease: protocol.FromStd(sp.pool.EffectiveLease()),
		Canceled: sp.op.CancelRequested, SessionOpen: false,
	})
}

// stepOf returns the step name of the path. The error never holds the name:
// the launcher chose it. Only a name that passed this check reaches the
// recorder, the store and an error text, so no later error holds an unchecked
// name.
//
// Defense in depth: the recorder checks the name too; this check stays so
// that a name never reaches the store or a log line unchecked.
func stepOf(r *http.Request) (string, error) {
	name := r.PathValue("step")
	if !job.ValidStepName(name) {
		return "", fmt.Errorf("%w: %s", runner.ErrInvalid, stepNameMessage())
	}

	return name, nil
}

// stepNameMessage returns the message of a step name that is not valid.
func stepNameMessage() string {
	return fmt.Sprintf("the step name is 1 to %d lowercase letters, digits and '-'", job.MaxStepName)
}

// stepBegin records the begin of the step in the path. For a step that
// changes resources, the launcher starts the process only after the answer.
func (h *Handler) stepBegin(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	sp, err := h.jobPhaseOf(r, c)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	name, err := stepOf(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.beginStep(ctx, &sp, name); err != nil {
		if errors.Is(err, job.ErrCanceled) || errors.Is(err, durable.ErrCanceled) {
			h.recordStepRefusal(r, c, &sp, name)
		}

		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// beginStep records the begin of the step name. It returns job.ErrCanceled after a
// cancel.
//
// Defense in depth: the store refuses a new step of a canceling job. The check here
// reads the cancel of the operation, and it does not rely on the state of the job.
func (h *Handler) beginStep(ctx context.Context, sp *sessionPhase, name string) error {
	if sp.op.CancelRequested {
		return fmt.Errorf("%w: no new step starts", job.ErrCanceled)
	}

	return h.recorder.BeginStep(ctx, sp.claim, name)
}

// actionStepRefused is the action of the audit entry of a step that does not start.
const actionStepRefused identity.Action = "runner.step.refused"

// recordStepRefusal writes the audit entry of a new step that a cancel refuses,
// through the shared denial limiter, as recordLogRefusal does for a chunk.
func (h *Handler) recordStepRefusal(r *http.Request, c *call, sp *sessionPhase, step string) {
	h.refusals.Record(r.Context(), r, identity.Principal{
		Subject: c.session.Runner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: string(sp.claim.Job),
	}, refusal.Denial{
		Action: actionStepRefused, Object: identity.NamespaceObject(sp.pool.Namespace),
		Reason: fmt.Sprintf("step refused: reason %s; claim %s token %d; job %s; step %s",
			reasonCanceled, c.session.Operation, c.session.Token, sp.claim.Job, step),
		ReasonWithin: nil, Window: 0,
	})
}

// readStepEnd reads and checks the body of a step end: the fields, then the
// runAs against the step user of the session. The proof of the session
// verified before this handler runs, so each refusal gets an audit entry. A
// body or a field that is not valid is refused before the phase is read. It
// answers 400 and returns false for a refusal.
func (h *Handler) readStepEnd(
	w http.ResponseWriter, r *http.Request, c *call,
) (protocol.StepEnd, *job.RunAs, bool) {
	req := protocol.StepEnd{
		ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, LogChunks: 0, LogSHA256: "",
		CleanupMode: "", SweepFailure: "", RunAs: nil, HelperDenials: nil, GitRefusals: nil,
	}

	ignored, err := decodeStepEnd(c.body, &req)
	if err == nil {
		err = checkStepEnd(&req)
	}

	if err != nil {
		h.recordUnphasedEndRefusal(r, c, endRefusedInvalid)
		h.writeError(r.Context(), w, err)

		return req, nil, false
	}

	h.noteRunner(r.Context(), c.session.Runner, ignored)

	runAs, ok := h.readRunAs(w, r, c, &req)

	return req, runAs, ok
}

// refuseUnphasedEnd answers a step end that err refuses before the server knows
// its phase. Fail closed: each refusal gets an entry. A report under a claim
// that is no longer the running claim has the reason claim-lost. Another error
// is a failure of the server and has the reason unavailable.
func (h *Handler) refuseUnphasedEnd(w http.ResponseWriter, r *http.Request, c *call, exitCode int, err error) {
	if h.refuseLateEnd(w, r, c, exitCode, err) {
		return
	}

	why := endRefusedUnavailable
	if errors.Is(err, runner.ErrClaimLost) {
		why = endRefusedClaimLost
	}

	h.recordUnphasedEndRefusal(r, c, why)
	h.writeError(r.Context(), w, err)
}

// stepEnd records the end of the step in the path, and checks that the log
// that the server holds is the log that the launcher says it sent.
func (h *Handler) stepEnd(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	req, runAs, ok := h.readStepEnd(w, r, c)
	if !ok {
		return
	}

	sp, err := h.jobPhaseOf(r, c)
	if err != nil {
		h.refuseUnphasedEnd(w, r, c, req.ExitCode, err)

		return
	}

	name, err := stepOf(r)
	if err != nil {
		h.recordEndRefusal(r, c, endRefusal{
			job: string(sp.claim.Job), namespace: sp.pool.Namespace, step: invalidStepLabel, why: endRefusedInvalid,
		})
		h.writeError(ctx, w, err)

		return
	}

	rec := job.StepRecord{
		Name:        name,
		Token:       sp.claim.Claim.Token,
		ExitCode:    req.ExitCode,
		StartedAt:   time.Time{},
		FinishedAt:  time.Time{},
		Log:         nil,
		Earlier:     nil,
		CleanupMode: job.CleanupMode(req.CleanupMode),
		RunAs:       runAs,
	}
	// The recorder compares the log with the count and the hash before it
	// writes, so a launcher that sends a wrong end changes nothing.
	want := job.LogExpectation{Chunks: req.LogChunks, SHA256: req.LogSHA256}
	if err = h.recorder.EndStepChecked(ctx, sp.claim, rec, want); err != nil {
		if h.refuseLateEnd(w, r, c, req.ExitCode, err) {
			return
		}

		// Fail closed: the answer is the answer of the sentinel, and each
		// refusal gets an audit entry. An error that endRefusalReason does not
		// know, for example a stale fence or a store that does not answer, has
		// the reason unavailable.
		h.recordEndRefusal(r, c, endRefusal{
			job: string(sp.claim.Job), namespace: sp.pool.Namespace, step: name, why: endRefusalReason(err),
		})

		h.writeError(ctx, w, err)

		return
	}

	if err = h.recordEndReports(r, c, &sp, name, &req); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// recordEndReports writes the audit entries of what the end of a stored step
// reports: a failed sweep, the helper denials and the refused git requests.
// They need their entries before the answer: when a write fails, the answer is
// 503, and the retry of the end writes the entries again.
func (h *Handler) recordEndReports(
	r *http.Request, c *call, sp *sessionPhase, step string, req *protocol.StepEnd,
) error {
	if req.SweepFailure != protocol.SweepFailureNone {
		if err := h.recordSweepFailure(r, c, sp, step, req.SweepFailure); err != nil {
			return err
		}
	}

	if err := h.recordHelperDenials(r, c, sp, step, req.HelperDenials); err != nil {
		return err
	}

	return h.recordStepGitRefusals(r, c, sp, step, req.GitRefusals)
}

// actionStepSweepFailed is the action of the audit entry of a step end that
// reports a failed sweep or a refused start.
const actionStepSweepFailed identity.Action = "runner.step.sweep-failed"

// recordSweepFailure writes the audit entry of a failed sweep, with the outcome
// failure. The entry names the reason, the claim, the job and the step. It
// holds no process name and no exit code.
func (h *Handler) recordSweepFailure(
	r *http.Request, c *call, sp *sessionPhase, step string, failure protocol.SweepFailure,
) error {
	rule := runner.AuditRule{Action: actionStepSweepFailed, Kind: audit.KindChange}

	return h.recordStepReport(r, stepReportKey(c, sp, rule.Action, step),
		func(ctx context.Context, suppressed int) error {
			e := h.entry(r, sp.pool.Namespace, c.session.Runner, rule, h.now())
			e.Outcome = audit.OutcomeFailure
			e.JobID = string(sp.claim.Job)
			e.Reason = fmt.Sprintf("sweep failed: reason %s; claim %s token %d; job %s; step %s%s",
				failure, c.session.Operation, c.session.Token, e.JobID, step, furtherReports(suppressed))

			return h.appendStepReport(ctx, r, sp, e)
		})
}

// actionStepEndRefused is the action of the audit entry of a refused exit
// report.
const actionStepEndRefused identity.Action = "runner.step.end-refused"

// The reasons of the audit entry of a refused exit report.
const (
	endRefusedConflict    = "conflict"
	endRefusedClaimLost   = "claim-lost"
	endRefusedCanceled    = "canceled"
	endRefusedInvalid     = "invalid"
	endRefusedUnavailable = "unavailable"
)

// The reasons of the unverified audit entry of an exit report that the server
// refuses before the proof check, or at it, in the order of the route. The
// reasons claim-lost and unavailable above are two of them.
const (
	endRefusedRelease        = "release"
	endRefusedBodyTooLarge   = "body-too-large"
	endRefusedBodyUnreadable = "body-unreadable"
	endRefusedBadProofHeader = "bad-proof-header"
	endRefusedSubjectBound   = "subject-bound"
	endRefusedUnknownSession = "unknown-session"
	endRefusedRetired        = "retired"
	endRefusedBadProof       = "bad-proof"
)

// endRefusalReason returns the audit reason of err, an error of the recorder
// for an exit report. An error that it does not know, for example a store that
// does not answer, has the reason unavailable, so that no refusal goes without
// an entry.
func endRefusalReason(err error) string {
	switch {
	case
		// Defense in depth: runner.ErrClaimLost wraps durable.ErrClaimLost today;
		// this term keeps the mapping if the wrap changes.
		errors.Is(err, runner.ErrClaimLost),
		errors.Is(err, durable.ErrClaimLost),
		errors.Is(err, job.ErrClaimLost):
		return endRefusedClaimLost
	case errors.Is(err, job.ErrCanceled), errors.Is(err, durable.ErrCanceled):
		return endRefusedCanceled
	case
		errors.Is(err, job.ErrConflict),
		// Defense in depth: ErrLogDiffers is an ErrConflict today; this term
		// keeps the mapping if that Is relation changes.
		errors.Is(err, job.ErrLogDiffers),
		errors.Is(err, durable.ErrStepDone):
		return endRefusedConflict
	case errors.Is(err, job.ErrInvalid), errors.Is(err, runner.ErrInvalid):
		return endRefusedInvalid
	default:
		return endRefusedUnavailable
	}
}

// recordEndRefusal writes the audit entry of a refused exit report, through the
// shared denial limiter, as recordLogRefusal does for a chunk. The entry names
// the reason, the claim, the job and the checked step name. It never holds the
// exit code or the hash of the log.
func (h *Handler) recordEndRefusal(r *http.Request, c *call, e endRefusal) {
	p := identity.Principal{
		Subject: c.session.Runner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: e.job,
	}

	reason := fmt.Sprintf("exit report refused: reason %s; claim %s token %d; job %s; step %s",
		e.why, c.session.Operation, c.session.Token, e.job, e.step)

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: actionStepEndRefused, Object: identity.NamespaceObject(e.namespace), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// endRefusal is what the audit entry of a refused exit report names, beside
// the claim of the session.
type endRefusal struct {
	job       string
	namespace namespace.Name
	step      string
	why       string
}

// invalidStepLabel stands in the audit entry in place of a step name that is
// not valid, so that an unchecked name never reaches the entry.
const invalidStepLabel = "(invalid)"

// recordUnphasedEndRefusal writes the audit entry of an exit report that the
// server refused after the proof check and before it knows the phase: a body
// or a field that is not valid, or a claim of the session that is not the
// running claim, for example after another runner took the phase. The entry
// takes the namespace from the runner and the job from the stored record of
// the claim of the session. A job or a step that the server
// cannot read stands as a fixed placeholder. A runner that the server cannot
// read leaves the namespace empty, so the entry lands in the installation
// scope. The entry is written in each case.
func (h *Handler) recordUnphasedEndRefusal(r *http.Request, c *call, why string) {
	ns, jobID := h.unphasedEndRefusalFacts(r.Context(), lateSessionOf(&c.session))

	step, err := stepOf(r)
	if err != nil {
		step = invalidStepLabel
	}

	h.recordEndRefusal(r, c, endRefusal{job: jobID, namespace: ns, step: step, why: why})
}

// unphasedEndRefusalFacts returns the namespace of the runner of s and the
// job of its claim, for the entry of a refused exit report. The reads run on a
// context that the client cannot cancel and that has its own deadline: a store
// that does not answer holds the request for at most endRefusalReadTimeout,
// and the entry then has the placeholder job and no namespace.
//
// Defense in depth: the audit recorder writes the entry with a context that
// the client cannot cancel, but these reads run before it. The detached
// context stays so that a client that closes the request cannot make the entry
// lose its job and its namespace, and the deadline stays so that a store that
// does not answer cannot hold the goroutine of the request without a limit.
// Neither relies on the context of the recorder or on the store of the
// sessions.
func (h *Handler) unphasedEndRefusalFacts(ctx context.Context, s lateSession) (namespace.Name, string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endRefusalReadTimeout)
	defer cancel()

	var ns namespace.Name

	rn, err := h.members.Runner(ctx, s.claim.Owner)
	if err != nil {
		h.logger.WarnContext(ctx, "select runner of a refused exit report failed",
			slog.String("session", s.id), slog.String("error", err.Error()))
	} else {
		ns = rn.Namespace
	}

	if s.job != "" {
		return ns, s.job
	}

	jobID := "(unknown)"

	if rec, lookupErr := h.handoffs.LookupClaim(ctx, s.claim); lookupErr == nil && rec.Job != "" {
		jobID = rec.Job
	}

	return ns, jobID
}

// endRefusalReadTimeout bounds the reads of the runner and of the claim for
// the entry of a refused exit report. It is the bound of the pre-proof entry.
const endRefusalReadTimeout = handoffAuditTimeout

// readRunAs checks the runAs of the step end. It answers 400 and writes the
// denial entry when the check refuses, and returns false then. It returns nil
// for a step end with no runAs.
func (h *Handler) readRunAs(w http.ResponseWriter, r *http.Request, c *call, req *protocol.StepEnd) (*job.RunAs, bool) {
	runAs, hasRunAs, err := checkRunAs(c.body, req, c.session.StepUser)
	if err != nil {
		h.recordUnphasedEndRefusal(r, c, endRefusedInvalid)
		h.writeError(r.Context(), w, err)

		return nil, false
	}

	if !hasRunAs {
		return nil, true
	}

	return &runAs, true
}

// checkRunAs checks the runAs of a step end against the step user of the
// session, and returns the value to store, or nil for none. A session with a
// step user needs a runAs that is the same user and group. A session with no
// step user needs none, and a runAs in its step end is refused. The grammar of
// the value is the grammar of the step user (runner.ParseRunAs), and its key is
// checked like the key of the step user.
func checkRunAs(body []byte, req *protocol.StepEnd, step *runner.StepUser) (job.RunAs, bool, error) {
	none := job.RunAs{UID: 0, GID: 0}

	if why := topLevelKeyReason(body, "runAs"); why != runner.StepUserOK {
		return none, false, fmt.Errorf("%w: the runAs key is not valid: %s", runner.ErrInvalid, why)
	}

	if len(req.RunAs) == 0 {
		if step != nil {
			return none, false, fmt.Errorf("%w: the step end of a session with a step user needs runAs",
				runner.ErrInvalid)
		}

		return none, false, nil
	}

	got, why := runner.ParseRunAs(req.RunAs)
	if why != runner.StepUserOK {
		return none, false, fmt.Errorf("%w: the runAs is not valid: %s", runner.ErrInvalid, why)
	}

	if step == nil {
		return none, false, fmt.Errorf("%w: the session has no step user, so its step end has no runAs",
			runner.ErrInvalid)
	}

	if got != *step {
		return none, false, fmt.Errorf("%w: the runAs is not the step user of the session", runner.ErrInvalid)
	}

	return job.RunAs{UID: got.UID, GID: got.GID}, true, nil
}

// stepEndBody is the body of a step end that tells a missing exit code from the
// exit code 0. Its ExitCode takes the place of the one of StepEnd.
type stepEndBody struct {
	protocol.StepEnd

	ExitCode *int `json:"exitCode"`
}

// decodeStepEnd decodes the body of a step end into req. It refuses a body with no
// exitCode, or with null: 0 is a success, so a missing or misspelled exit code must
// never read as 0.
func decodeStepEnd(body []byte, req *protocol.StepEnd) (int, error) {
	in := stepEndBody{StepEnd: *req, ExitCode: nil}

	ignored, err := decodeBody(body, &in)
	if err != nil {
		return 0, err
	}

	if in.ExitCode == nil {
		return 0, fmt.Errorf("%w: a step end needs its exitCode", runner.ErrInvalid)
	}

	*req = in.StepEnd
	req.ExitCode = *in.ExitCode

	return ignored, nil
}

// checkStepEnd checks the fields of the end of a step that the server does not
// take from its own records.
func checkStepEnd(req *protocol.StepEnd) error {
	// Allowlists: the cleanup mode must be one of three values, also on the
	// first end of a step, and the sweep failure one of the values or empty.
	if _, err := job.ParseCleanupMode(string(req.CleanupMode)); err != nil {
		return fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	if _, err := job.ParseSweepFailure(string(req.SweepFailure)); err != nil {
		return fmt.Errorf("%w: %w", runner.ErrInvalid, err)
	}

	switch {
	case req.ExitCode < -1 || req.ExitCode > job.MaxExitCode:
		return fmt.Errorf("%w: the exit code is -1 to %d", runner.ErrInvalid, job.MaxExitCode)
	case req.LogChunks < 0 || req.LogChunks > protocol.MaxLogChunksPerStep:
		return fmt.Errorf("%w: a step has 0 to %d log chunks", runner.ErrInvalid, protocol.MaxLogChunksPerStep)
	case req.LogChunks > 0 && !job.ValidHash(req.LogSHA256):
		return fmt.Errorf("%w: the hash of the log is not a SHA-256 in hex", runner.ErrInvalid)
	}

	if err := checkHelperDenials(req.HelperDenials); err != nil {
		return err
	}

	return checkGitRefusals(req.GitRefusals)
}

// checkHelperDenials checks the helper denials of a step end. Each entry has a
// known reason, at most once, and a count from 1 to protocol.MaxHelperDenialCount.
//
// Defense in depth: the launcher builds these entries from its own reasons; this
// check stays so that a launcher of another release, or another client, cannot
// store an unknown reason or an unbounded count. It does not rely on the audit
// store or on the decoder.
func checkHelperDenials(ds []protocol.HelperDenial) error {
	// The entries of a step end are bounded: one entry for each reason.
	if maxEntries := len(protocol.HelperDeniedReasons()); len(ds) > maxEntries {
		return fmt.Errorf("%w: a step end has at most %d helper denial entries", runner.ErrInvalid, maxEntries)
	}

	seen := make(map[protocol.HelperDeniedReason]bool, len(ds))

	for _, d := range ds {
		// Defense in depth: the reason enum below refuses a line break too; this
		// check stays so that the text of the audit entry never holds one.
		if strings.ContainsAny(string(d.Reason), "\r\n") {
			return fmt.Errorf("%w: the helper denial reason has a line break", runner.ErrInvalid)
		}

		if !knownHelperReason(d.Reason) {
			return fmt.Errorf("%w: the helper denial reason is not valid", runner.ErrInvalid)
		}

		if seen[d.Reason] {
			return fmt.Errorf("%w: a helper denial reason is listed twice", runner.ErrInvalid)
		}

		seen[d.Reason] = true

		if d.Count < 1 || d.Count > protocol.MaxHelperDenialCount {
			return fmt.Errorf("%w: a helper denial count is 1 to %d", runner.ErrInvalid,
				protocol.MaxHelperDenialCount)
		}
	}

	return nil
}

// knownHelperReason reports whether r is one of the reasons of the helper socket.
func knownHelperReason(r protocol.HelperDeniedReason) bool {
	return slices.Contains(protocol.HelperDeniedReasons(), r)
}

// actionHelperDenied is the action of the audit entry of the connections that
// the helper socket of a step refused.
const actionHelperDenied identity.Action = "runner.helper.denied"

// recordHelperDenials writes the audit entry of the helper denials of a step
// end, with the outcome denied. The entry names each reason and its count. A
// step end with no denial writes no entry.
func (h *Handler) recordHelperDenials(
	r *http.Request, c *call, sp *sessionPhase, step string, denials []protocol.HelperDenial,
) error {
	if len(denials) == 0 {
		return nil
	}

	parts := make([]string, 0, len(denials))
	for _, d := range denials {
		parts = append(parts, fmt.Sprintf("%s %d", d.Reason, d.Count))
	}

	rule := runner.AuditRule{Action: actionHelperDenied, Kind: audit.KindChange}

	return h.recordStepReport(r, stepReportKey(c, sp, rule.Action, step),
		func(ctx context.Context, suppressed int) error {
			e := h.entry(r, sp.pool.Namespace, c.session.Runner, rule, h.now())
			e.Outcome = audit.OutcomeDenied
			e.JobID = string(sp.claim.Job)
			e.Reason = fmt.Sprintf(
				"helper connections refused: %s; claim %s token %d; job %s; step %s%s",
				strings.Join(
					parts,
					", ",
				),
				c.session.Operation,
				c.session.Token,
				e.JobID,
				step,
				furtherReports(suppressed),
			)

			return h.appendStepReport(ctx, r, sp, e)
		})
}

// putLog stores one chunk of the log of a step. The proof signed the hash of
// the body, so the handler compares it with the bytes that it got before the
// recorder stores any of them.
//
// Each refusal of the chunk, by the handler or by the recorder, writes an
// audit entry with its reason (refuseLog). The handler resolves the phase
// first, so that each entry names the claim and the job.
func (h *Handler) putLog(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	sp, err := h.jobPhaseOf(r, c)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	chunk, err := readLogChunk(r, c)
	if refused, ok := errors.AsType[*logRefusalError](err); ok {
		h.refuseLog(w, r, c, &sp, refused)

		return
	}

	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	err = h.recorder.AppendLogCapped(ctx, sp.claim, job.CappedChunk{
		Step: chunk.step, Seq: chunk.seq, Body: bytes.NewReader(chunk.data), Caps: sessionLogCaps(),
	})
	if err != nil {
		// A refusal of the recorder gets its own message and an audit entry.
		// Other errors keep the answer of their sentinel.
		if refused, ok := logRefusalOf(err, chunk.step, chunk.seq); ok {
			refused.source = err
			h.refuseLog(w, r, c, &sp, refused)

			return
		}

		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// logChunk is a log chunk that passed the checks of the handler: the checked
// step name, the number and the bytes.
type logChunk struct {
	step string
	seq  int
	data []byte
}

// readLogChunk checks the path values and reads the body of a log chunk. A
// refusal of the chunk is a *logRefusalError; other errors keep their sentinel.
func readLogChunk(r *http.Request, c *call) (logChunk, error) {
	var chunk logChunk

	// The name is checked first, so that no later entry holds an unchecked
	// name. The entry of a name that is not valid holds no name.
	name, err := stepOf(r)
	if err != nil {
		return chunk, invalidLog(logRefusedStepInvalid, "", stepNameMessage())
	}

	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq < 0 {
		return chunk, invalidLog(logRefusedNameOrNumber, name,
			fmt.Sprintf("the number of a log chunk is 0 to %d", protocol.MaxLogChunksPerStep-1))
	}

	if seq >= protocol.MaxLogChunksPerStep {
		return chunk, invalidLog(logRefusedCapChunkNumber, name, logCapMessage)
	}

	// The read stops one byte above the bound, so a body of any size costs at
	// most MaxSessionLogChunk+1 bytes of memory.
	data, err := io.ReadAll(io.LimitReader(r.Body, protocol.MaxSessionLogChunk+1))
	if err != nil {
		// The answer stays 400 invalid of the sentinel, and the refusal gets an
		// audit entry.
		return chunk, &logRefusalError{
			reason: logRefusedBodyUnreadable, step: name,
			cause:  fmt.Errorf("%w: the body is not readable", runner.ErrInvalid),
			source: nil, status: 0, body: protocol.Error{Code: "", Message: "", Supported: ""},
		}
	}

	// Defense in depth: the read limit above stops the read at one byte over
	// the bound, and the recorder checks the larger job model bound; this check
	// stays so that the session path keeps its own bound with neither of them.
	if len(data) > protocol.MaxSessionLogChunk {
		return chunk, invalidLog(logRefusedChunkTooLarge, name,
			fmt.Sprintf("a log chunk has at most %d bytes", protocol.MaxSessionLogChunk))
	}

	// Defense in depth: the proof check refuses a header that is not a
	// SHA-256 before the session is known; this check stays so that a new
	// caller of putLog cannot store a chunk with no signed hash.
	if len(c.contentSHA256) != sha256.Size {
		return chunk, invalidLog(logRefusedHashHeader, name,
			fmt.Sprintf("the %s header is not a SHA-256 in hex", protocol.HeaderContentSHA256))
	}

	// The proof signed the header, so a body with another hash is a proof that
	// does not verify: bad-proof, as for the other session paths.
	got := sha256.Sum256(data)
	if err = runner.CheckContentHash(c.contentSHA256, got[:]); err != nil {
		return chunk, &logRefusalError{
			reason: logRefusedHashBody, step: name, cause: fmt.Errorf("log chunk: %w", err),
			source: nil, status: 0, body: protocol.Error{Code: "", Message: "", Supported: ""},
		}
	}

	return logChunk{step: name, seq: seq, data: data}, nil
}

// actionFinishRefused is the action of the audit entry of a refused finish.
const actionFinishRefused identity.Action = "runner.finish.refused"

// actionLogRefused is the action of the audit entry of a refused log chunk.
const actionLogRefused identity.Action = "runner.log.refused"

// The reasons of the audit entry of a refused log chunk.
const (
	logRefusedCapChunkNumber = "cap-chunk-number"
	logRefusedCapStep        = "cap-step"
	logRefusedCapPhase       = "cap-phase"
	logRefusedBodyUnreadable = "body-unreadable"
	logRefusedChunkTooLarge  = "chunk-too-large"
	logRefusedHashHeader     = "hash-header"
	logRefusedHashMismatch   = "hash-mismatch"
	logRefusedOutOfOrder     = "out-of-order"
	logRefusedStepInvalid    = "step-invalid"
	logRefusedNameOrNumber   = "name-or-number-invalid"
	logRefusedHashBody       = "hash-body"
	logRefusedUnknown        = "unknown"
)

// logCapMessage is the message of a chunk that a cap of the log refused.
const logCapMessage = "the log of the step or of the phase is at its cap"

// logRefusalError is the refusal of a log chunk: the audit reason, the checked
// step name (empty when the name is not valid) and the answer. When cause is
// not nil, the answer is the answer of cause (writeError), and status and body
// are not used. source is the error of the recorder for the log line, or nil when the
// handler refused the chunk itself.
type logRefusalError struct {
	reason string
	step   string
	cause  error
	source error
	status int
	body   protocol.Error
}

// Error implements error with the message of the answer, or the text of cause.
func (e *logRefusalError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}

	return e.body.Message
}

// unknownLog returns the refusal of a chunk of step that no rule of
// logRefusalOf knows. Its answer is the answer of err.
func unknownLog(step string, err error) *logRefusalError {
	return &logRefusalError{
		reason: logRefusedUnknown, step: step, cause: err, source: nil,
		status: 0, body: protocol.Error{Code: "", Message: "", Supported: ""},
	}
}

// invalidLog returns the refusal of a chunk of step with the reason and the
// answer 400 invalid with message.
func invalidLog(reason, step, message string) *logRefusalError {
	return &logRefusalError{
		reason: reason, step: step, cause: nil, source: nil, status: http.StatusBadRequest,
		body: protocol.Error{Code: protocol.ErrorInvalid, Message: message, Supported: ""},
	}
}

// logRefusalOf returns the answer and the audit reason of err, when err is the
// refusal of chunk seq of step by the recorder: a cap of the log, the order of
// the chunks or the name and the number of the chunk (400 invalid), or the
// hash of a stored chunk (409 conflict). An unknown cap or chunk rule is a
// refusal with the reason unknown and the answer of err. It reports false for
// any other error.
func logRefusalOf(err error, step string, seq int) (*logRefusalError, bool) {
	if capErr, ok := errors.AsType[*job.LogCapError](err); ok {
		switch capErr.Cap {
		case job.LogCapStepChunks:
			return invalidLog(logRefusedCapChunkNumber, step, logCapMessage), true
		case job.LogCapStepBytes:
			return invalidLog(logRefusedCapStep, step, logCapMessage), true
		case job.LogCapPhaseChunks, job.LogCapPhaseBytes:
			return invalidLog(logRefusedCapPhase, step, logCapMessage), true
		default:
			// Fail closed: an unknown cap keeps the answer of its sentinel, and
			// gets an audit entry.
			return unknownLog(step, err), true
		}
	}

	chunkErr, ok := errors.AsType[*job.ChunkError](err)
	if !ok {
		return nil, false
	}

	switch chunkErr.Rule {
	case job.ChunkOutOfOrder:
		return invalidLog(logRefusedOutOfOrder, step,
			fmt.Sprintf("chunk %d of step %s is not the next one, which is %d", seq, step, chunkErr.Next)), true
	case job.ChunkHashMismatch:
		refused := invalidLog(logRefusedHashMismatch, step,
			fmt.Sprintf("chunk %d of step %s has another hash", seq, step))
		refused.status, refused.body.Code = http.StatusConflict, protocol.ErrorConflict

		return refused, true
	case job.ChunkNameOrNumberInvalid:
		return invalidLog(logRefusedNameOrNumber, step, "the step name or the number of the log chunk is not valid"),
			true
	default:
		// Fail closed: an unknown rule keeps the answer of its sentinel, and
		// gets an audit entry.
		return unknownLog(step, err), true
	}
}

// refuseLog writes the audit entry of the refused log chunk and answers it. A
// refusal with a cause gets the answer of the cause.
func (h *Handler) refuseLog(
	w http.ResponseWriter, r *http.Request, c *call, sp *sessionPhase, refused *logRefusalError,
) {
	h.recordLogRefusal(r, c, sp, refused.step, refused.reason)

	if refused.cause != nil {
		h.writeError(r.Context(), w, refused.cause)

		return
	}

	line := refusedRequest{err: refused, status: refused.status, body: refused.body, reason: refused.reason}
	if refused.source != nil {
		line.err = refused.source
	}

	h.writeRefusal(r.Context(), w, line)
}

// sessionLogCaps returns the caps of the log of a job session, from the limits
// of the protocol. The recorder checks them in the transaction that reserves a
// chunk.
func sessionLogCaps() job.LogCaps {
	return job.LogCaps{
		ChunksPerStep: protocol.MaxLogChunksPerStep, BytesPerStep: protocol.MaxLogBytesPerStep,
		ChunksPerPhase: protocol.MaxLogChunksPerPhase, BytesPerPhase: protocol.MaxLogBytesPerPhase,
	}
}

// recordLogRefusal writes the audit entry of a refused log chunk, through the
// shared denial limiter: for one runner and one namespace, the first refusal of
// a window writes an entry and the limiter counts the others. The entry names
// the reason, the claim, the job and the checked step. It never holds the bytes
// of the chunk, and never holds a step name that is not valid (step empty).
func (h *Handler) recordLogRefusal(r *http.Request, c *call, sp *sessionPhase, step, why string) {
	p := identity.Principal{
		Subject: c.session.Runner, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: string(sp.claim.Job),
	}

	if step == "" {
		step = "(not valid)"
	}

	reason := fmt.Sprintf("log chunk refused: reason %s; claim %s token %d; job %s; step %s",
		why, c.session.Operation, c.session.Token, sp.claim.Job, step)

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: actionLogRefused, Object: identity.NamespaceObject(sp.pool.Namespace), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// finish ends the phase with the outcome of the launcher. A second finish
// finds the claim ended and answers claim-lost.
func (h *Handler) finish(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	req, ignored, err := decodeFinish(c.body)
	if err != nil {
		h.refuseBody(r, actionFinishRefused, c.session.Runner)
		h.writeError(ctx, w, err)

		return
	}

	h.noteRunner(ctx, c.session.Runner, ignored)

	if err = checkFinishMessage(req.Message); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	sp, err := h.phaseOf(r, &c.session)
	if err != nil {
		h.recordLate(r, lateSessionOf(&c.session), finishReport(req.Succeeded), err)
		h.writeError(ctx, w, err)

		return
	}

	if sp.sweep {
		err = fmt.Errorf("finish of a sweep session: %w", errSweepNoFinish)
		h.recordSweepFinishRefusal(r, c, identity.NamespaceObject(sp.pool.Namespace), err)
		h.writeError(ctx, w, err)

		return
	}

	if h.claimer == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this server cannot finish a phase", runner.ErrNotFound))

		return
	}

	if !h.checkFinishApply(w, r, &sp, c.session.Runner) {
		return
	}

	if err = h.finishUnstoredState(ctx, c, &sp, unstoredStateOf(req.UnstoredState)); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.finishPhase(ctx, &sp, outcomeOf(&req)); err != nil {
		if errors.Is(err, job.ErrUnprovenSuccess) {
			h.recordUnprovenFinish(r, c, &sp)
		}

		h.recordLate(r, lateSessionOf(&c.session), finishReport(req.Succeeded), err)
		h.writeError(ctx, w, err)

		return
	}

	// The message is the launcher's text and may quote the output of a tool,
	// so the log holds the outcome and never the message.
	h.logger.InfoContext(ctx, "launcher finished a phase", slog.String("session", c.session.ID),
		slog.String("operation", c.session.Operation), slog.Bool("succeeded", req.Succeeded))
	w.WriteHeader(http.StatusNoContent)
}

// checkFinishApply proves that the finish names an apply phase of a job whose
// claim is accepted. A handler with no job reader denies every finish:
// phaseOf refuses only a job that a restore ended, and not this case.
//
// Defense in depth: the apply gate of the claimer denies the finish of an
// apply phase too; this check stays so that the session layer denies alone.
func (h *Handler) checkFinishApply(
	w http.ResponseWriter, r *http.Request, sp *sessionPhase, runnerID string,
) bool {
	if h.jobs == nil {
		h.writeError(r.Context(), w, fmt.Errorf("%w: this server cannot read the job of a phase", runner.ErrNotFound))

		return false
	}
	if err := h.checkApplyPhase(r, sp, runnerID); err != nil {
		h.writeError(r.Context(), w, err)

		return false
	}

	return true
}

// leaseLossReporter accepts a verified loss without accepting a finish.
type leaseLossReporter interface {
	ReportLeaseLoss(ctx context.Context, pc job.PhaseClaim) error
}

// finishPhase ends the phase of sp with the outcome o. It refuses a success that
// the step records or the stored plan of the job do not support.
//
// Defense in depth: the claimer in pkg/job checks these records in its write
// too. The check here stays so that a runner cannot report a success that did not
// happen to another claimer, and it does not rely on the claimer.
func (h *Handler) finishPhase(ctx context.Context, sp *sessionPhase, o job.Outcome) error {
	if o.Succeeded {
		j, err := h.jobs.Get(ctx, sp.claim.Job)
		if err != nil {
			return fmt.Errorf("get job: %w", err)
		}

		if err = job.CheckSuccess(&j, sp.claim.Phase, sp.claim.Claim.Token); err != nil {
			return h.refuseSuccess(ctx, sp, o, err)
		}
	}

	if err := h.claimer.Finish(ctx, sp.claim, o); err != nil {
		return fmt.Errorf("finish the phase: %w", err)
	}

	return nil
}

// refuseSuccess keeps the reported loss even though the runner has no
// proof of success. phaseOf has checked the session and operation owner.
// The store rechecks the fence and claim before opening anything.
func (h *Handler) refuseSuccess(ctx context.Context, sp *sessionPhase, o job.Outcome, proofErr error) error {
	if store, ok := h.jobs.(leaseLossReporter); ok && o.LeaseLost && errors.Is(proofErr, job.ErrUnprovenSuccess) {
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), endRefusalReadTimeout)
		defer cancel()
		if err := store.ReportLeaseLoss(write, sp.claim); err != nil {
			return fmt.Errorf("record the reported lease loss: %w", err)
		}
	}
	return fmt.Errorf("check the success of the phase: %w", proofErr)
}

// recordUnprovenFinish writes the audit entry of a success that the job record
// does not support.
func (h *Handler) recordUnprovenFinish(r *http.Request, c *call, sp *sessionPhase) {
	var p identity.Principal

	p.Subject, p.JobID = c.session.Runner, string(sp.claim.Job)
	reason := fmt.Sprintf(
		"finish refused: the records of the phase do not support its success; claim %s token %d; phase %d",
		c.session.Operation,
		c.session.Token,
		sp.claim.Phase,
	)

	h.refusals.Record(r.Context(), r, p, refusal.Denial{
		Action: actionFinishRefused, Object: identity.NamespaceObject(sp.pool.Namespace), Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
}

// stateNamePattern matches the name of a state in a count: a SHA-256 in lower case
// hexadecimal.
var stateNamePattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// decodeFinish decodes the body of a finish and checks its count. It also returns the
// number of the members that the server ignored. A report with no number,
// with a number below 0 or with no valid name of the state is not valid. A finish with no count is valid.
func decodeFinish(body []byte) (protocol.Finish, int, error) {
	req := protocol.Finish{Succeeded: false, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil}

	ignored, err := decodeBody(body, &req)
	if err != nil {
		return req, 0, err
	}

	left := req.ResourcesLeft
	if left != nil && (left.Count == nil || *left.Count < 0 || !stateNamePattern.MatchString(left.State)) {
		return req, 0, fmt.Errorf("%w: the count of the resources is not valid", runner.ErrInvalid)
	}

	if unf := unstoredStateOf(req.UnstoredState); unf != nil {
		if err := unf.Validate(); err != nil {
			return req, 0, fmt.Errorf("%w: the recovery file report is not valid: %w", runner.ErrInvalid, err)
		}
	}

	return req, ignored, nil
}

// unstoredStateOf converts the wire report into the job model report.
func unstoredStateOf(in *protocol.UnstoredState) *job.UnstoredState {
	if in == nil {
		return nil
	}

	var size *int64
	if in.Size != nil {
		v := *in.Size
		size = &v
	}

	return &job.UnstoredState{
		Step: in.Step, Result: in.Result, Reason: in.Reason, Size: size, SHA256: in.SHA256,
	}
}

// outcomeOf returns the outcome of the phase that req ends.
func outcomeOf(req *protocol.Finish) job.Outcome {
	o := job.Outcome{
		Succeeded: req.Succeeded, Message: req.Message, ResourcesLeft: nil, LeaseLost: req.LeaseLost,
		UnstoredState: unstoredStateOf(req.UnstoredState),
	}
	if left := req.ResourcesLeft; left != nil && left.Count != nil {
		o.ResourcesLeft = &job.ResourceCount{Resources: *left.Count, State: left.State}
	}

	return o
}

// checkFinishMessage checks the reason of a failed phase: valid text of at
// most maxFinishMessage bytes with no control, format or separator character
// but a line feed or a tab. The server never writes the reason to its log or
// to a header; the line feed stays because a reason can have more than one
// line.
func checkFinishMessage(m string) error {
	if len(m) > maxFinishMessage || !utf8.ValidString(m) {
		return fmt.Errorf("%w: the reason is at most %d bytes of text", runner.ErrInvalid, maxFinishMessage)
	}

	if strings.ContainsFunc(m, func(r rune) bool { return ident.IsHiddenRuneExcept(r, '\n', '\t') }) {
		return fmt.Errorf("%w: the reason has a control, format or separator character", runner.ErrInvalid)
	}

	return nil
}

// signedSessionRequest binds a proof to the same request fields for both
// live and ended sessions.
func signedSessionRequest(r *http.Request, sum []byte) runner.Signed {
	return runner.Signed{Method: r.Method, PathQuery: r.URL.RequestURI(), BodySHA256: sum}
}

func checkSessionAssignment(spec *job.Spec, kind job.PhaseKind, claimed int) error {
	// Defense in depth: check the stored declaration independently of job start and the launcher.
	if err := spec.CheckDisplay(); err != nil {
		return fmt.Errorf("assignment: %w", err)
	}

	// Defense in depth: a restored operation and job may disagree. Never
	// give a launcher inputs outside the version it claimed.
	version, err := spec.AssignmentVersion(kind)
	if err != nil || !job.AssignmentMatches(claimed, version) {
		return fmt.Errorf("%w: job inputs do not match the claimed assignment", runner.ErrInvalid)
	}
	return nil
}
