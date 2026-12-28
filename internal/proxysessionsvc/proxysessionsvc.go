// Package proxysessionsvc is the service of the job proxy session and of the
// proxy settings of a runner pool. It renders the joined proxy rules of the
// claim of a proxy session, hands the sealed upstream credential of a pool to
// a live proxy session, and reads and saves the proxy settings of a pool. It
// seals the upstream credential with the data key of the namespace, under the
// scope of the stable pool ID.
//
// It checks no grant: the route declares the action of each call. It checks
// the kind of the session and the claim of the session at the point of use.
package proxysessionsvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/rulestore"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/secret"
)

// Fixed reasons of a refusal. An answer, a log line and an audit entry hold
// these, never the text of a library error, the upstream URL or the
// credential.
const (
	// ReasonWrongSessionKind: a session of another kind called a path of the
	// proxy session.
	ReasonWrongSessionKind = "wrong-session-kind"
	// ReasonRulesNotRenderable: a proxy rule of the unit has a template with
	// no value before the job starts.
	ReasonRulesNotRenderable = "rules-not-renderable"
	// ReasonNoUpstream: the pool names no upstream proxy or no credential.
	ReasonNoUpstream = "no-upstream"
	// ReasonClaimLost: the claim of the session is not live.
	ReasonClaimLost = "claim-lost"
	// ReasonCanceled: a cancel of the job of the session runs.
	ReasonCanceled = "canceled"
	// ReasonNotJobOfPool: the job of the claim is not a job of the namespace
	// of the pool, or its unit has no stable ID.
	ReasonNotJobOfPool = "not-a-job-of-the-pool"
	// ReasonUnsealFailed: the stored credential does not unseal or fails the
	// check of its text.
	ReasonUnsealFailed = "unseal-failed"
	// ReasonNoProxyOperation: the claim is a sweep, or its job has no proxy
	// operation.
	ReasonNoProxyOperation = "no-proxy-operation"
	// ReasonIsolation: the unit of the claim has proxy rules, and the isolation
	// kind of the runner cannot keep them.
	ReasonIsolation = "isolation-refused"
	// ReasonNoProxyRules: the unit of the claim has no proxy rule, so its claim has
	// no job proxy that could use the credential.
	ReasonNoProxyRules = "no-proxy-rules"
	// ReasonSettingsInvalid: a save of the proxy settings did not pass a
	// check. The entry names the field and never the value.
	ReasonSettingsInvalid = "settings-invalid"
	// ReasonUpstreamEndpointChanged: a save moved the upstream proxy to another
	// endpoint and named no credential, so the save cleared the stored one.
	ReasonUpstreamEndpointChanged = "upstream-endpoint-changed"
)

// Sources of the proxy settings of a pool.
const (
	// SourceDefault is the source of a pool with no saved settings.
	SourceDefault = "default"
	// SourceSet is the source of a pool with saved settings.
	SourceSet = "set"
)

// Limits of the upstream credential.
const (
	// MaxUsernameBytes is the longest user name of the upstream credential.
	MaxUsernameBytes = 256
	// MaxPasswordBytes is the longest password of the upstream credential.
	MaxPasswordBytes = 1024
	// maxSealedPlainBytes is the longest sealed form of a credential before
	// the seal: the JSON object with the user name and the password. Both
	// fields at their longest, with each byte escaped in the worst way that
	// the checks allow, stay far below it.
	maxSealedPlainBytes = 8 << 10
)

// maxRetries is the number of times that a save with no If-Match reads the
// version again after a concurrent save. The last write wins.
const maxRetries = 3

// changeEvent is the key of the change that names the event of an entry.
const changeEvent = "event"

var (
	// ErrMissing reports a dependency that the Config of New does not give.
	ErrMissing = errors.New("a dependency is missing")
	// ErrWrongSessionKind reports a session of another kind than proxy.
	ErrWrongSessionKind = errors.New("the session is not a proxy session")
	// ErrRulesNotRenderable reports a proxy rule of the unit that does not
	// render before the job starts. The proxy does not start without rules.
	ErrRulesNotRenderable = errors.New("the proxy rules of the unit cannot be rendered before the job starts")
	// ErrNoUpstream reports a pool with no upstream proxy or no credential.
	ErrNoUpstream = errors.New("the pool has no upstream proxy credential")
	// ErrUnseal reports a credential that does not unseal. The text never
	// holds the credential.
	ErrUnseal = errors.New("the upstream credential cannot be unsealed")
	// ErrSeal reports a credential that the secret service did not seal. The
	// text never holds the credential.
	ErrSeal = errors.New("the upstream credential cannot be sealed")
)

// Sealer seals and unseals values under a scope. *secret.Service meets it.
type Sealer interface {
	Encrypt(ctx context.Context, scope secret.Scope, plaintexts [][]byte) ([][]byte, error)
	Decrypt(ctx context.Context, scope secret.Scope, ciphertexts [][]byte) ([][]byte, error)
}

// Namespaces gives the namespace of a write with its current fence.
// *namespace.Service meets it.
type Namespaces interface {
	// WritableHere returns the namespace called name when this installation
	// may write to it.
	WritableHere(ctx context.Context, name namespace.Name) (namespace.Namespace, error)
}

// Operations reads a durable operation. durable.Store meets it.
type Operations interface {
	// Get returns the operation id, or durable.ErrNotFound.
	Get(ctx context.Context, id durable.ID) (durable.Operation, error)
}

// Claims reads the record of a claim. runner.SessionStore meets it.
type Claims interface {
	// LookupClaim returns the record of the claim c, runner.ErrNotFound or
	// runner.ErrClaimLost.
	LookupClaim(ctx context.Context, c durable.Claim) (runner.ClaimRecord, error)
}

// Jobs reads a job. job.Store meets it.
type Jobs interface {
	// Get returns the job id, or job.ErrNotFound.
	Get(ctx context.Context, id job.ID) (job.Job, error)
}

// Runners reads a runner. runner.Store meets it.
type Runners interface {
	// Runner returns the runner id, or runner.ErrNotFound.
	Runner(ctx context.Context, id string) (runner.Runner, error)
}

// Units finds a unit by its stable ID. inventory.Reader meets it.
type Units interface {
	// GetUnit returns the live unit with the stable ID unitID, or
	// inventory.ErrUnitNotFound.
	GetUnit(ctx context.Context, unitID string) (inventory.Entry, error)
}

// Appender appends an audit entry. audit.Store meets it.
type Appender interface {
	Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error)
}

// Config holds the dependencies of a Service. Every field except Now is
// required.
type Config struct {
	Settings   runner.PoolProxyStore
	Rules      rulestore.RuleStore
	Secrets    Sealer
	Namespaces Namespaces
	Operations Operations
	Claims     Claims
	Jobs       Jobs
	Runners    Runners
	Units      Units
	Audit      Appender
	// Logger records an audit entry of a refusal that could not be written.
	Logger *slog.Logger
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Service serves the proxy session and the proxy settings of a pool.
type Service struct {
	settings   runner.PoolProxyStore
	rules      rulestore.RuleStore
	secrets    Sealer
	namespaces Namespaces
	operations Operations
	claims     Claims
	jobs       Jobs
	runners    Runners
	units      Units
	audit      Appender
	logger     *slog.Logger
	now        func() time.Time
}

// New returns a Service. It returns ErrMissing when cfg lacks a dependency.
func New(cfg Config) (*Service, error) {
	for _, dep := range []struct {
		set  bool
		name string
	}{
		{cfg.Settings != nil, "the pool proxy store"},
		{cfg.Rules != nil, "the rule store"},
		{cfg.Secrets != nil, "the secret service"},
		{cfg.Namespaces != nil, "the namespace service"},
		{cfg.Operations != nil, "the durable operations"},
		{cfg.Claims != nil, "the claim records"},
		{cfg.Jobs != nil, "the job reader"},
		{cfg.Runners != nil, "the runner reader"},
		{cfg.Units != nil, "the unit reader"},
		{cfg.Audit != nil, "the audit store"},
		{cfg.Logger != nil, "the logger"},
	} {
		if !dep.set {
			return nil, fmt.Errorf("proxy session service: %w: %s", ErrMissing, dep.name)
		}
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	return &Service{
		settings: cfg.Settings, rules: cfg.Rules, secrets: cfg.Secrets, namespaces: cfg.Namespaces,
		operations: cfg.Operations, claims: cfg.Claims, jobs: cfg.Jobs, runners: cfg.Runners, units: cfg.Units,
		audit: cfg.Audit, logger: cfg.Logger, now: now,
	}, nil
}

// Credential is the upstream proxy credential of a pool.
type Credential struct {
	Username string
	Password string
}

// CredentialChange is the change of the credential in a save. With Present
// false, the save keeps the stored credential. With Present true, a nil Value
// removes it and a Value replaces it.
type CredentialChange struct {
	Present bool
	Value   *Credential
}

// Settings is the effective proxy settings of a pool. It never holds the
// credential: CredentialSet says whether the pool has one.
type Settings struct {
	AllowedRanges []string
	UpstreamURL   string
	CredentialSet bool
	// Source is SourceDefault for a pool with no saved settings, or SourceSet.
	Source    string
	Version   int64
	UpdatedBy string
	UpdatedAt time.Time
}

// PutRequest is one save of the proxy settings of a pool.
type PutRequest struct {
	Pool          runner.Pool
	AllowedRanges []string
	UpstreamURL   string
	Credential    CredentialChange
	// IfMatch is the version that the writer read, in decimal. When it is not
	// empty and it is not the stored version, the save fails with
	// runner.ErrConflict and changes nothing. When it is empty, the last write
	// wins.
	IfMatch string
	// Entry is the audit entry of the caller. The service sets the time, the
	// namespace, the action, the kind and the changes.
	Entry audit.Entry
}

// SessionRequest names a proxy session and the pool of its runner. Entry is
// the audit entry of the caller: the service sets the time, the namespace, the
// action, the kind and the changes.
type SessionRequest struct {
	Session runner.Session
	Pool    runner.Pool
	Entry   audit.Entry
}

// AssignmentRequest is the read of the proxy assignment of a proxy session.
type AssignmentRequest struct {
	SessionRequest

	// ServerHost is the host of this server, for the tunnel rule.
	ServerHost string
}

// Rule is one rendered proxy rule with the scope that holds it.
type Rule struct {
	jobproxy.RenderedRule

	// Scope is "namespace" or "unit".
	Scope string
}

// Assignment is the proxy assignment of a proxy session. It holds no secret.
type Assignment struct {
	Namespace     namespace.Name
	Unit          string
	Operation     jobproxy.Operation
	Rules         []Rule
	RulesDigest   string
	ServerHost    string
	AllowedRanges []string
	UpstreamURL   string
}

// Settings returns the effective proxy settings of pool. A pool with no saved
// settings has no range, no upstream proxy and the source SourceDefault.
func (s *Service) Settings(ctx context.Context, pool runner.Pool) (Settings, error) {
	rec, found, err := s.record(ctx, pool.ID)
	if err != nil {
		return Settings{}, err
	}

	source := SourceDefault
	if found {
		source = SourceSet
	}

	return settingsOf(rec, source), nil
}

// PutSettings saves the proxy settings of req.Pool and returns the effective
// settings. It returns runner.ErrInvalid for a range, an upstream URL or a
// credential that the checks refuse, runner.ErrConflict for a stale IfMatch,
// runner.ErrNotFound for a pool that does not exist, and namespace.ErrFenced
// for a stale fence. The store writes the audit entry in the transaction of
// the save, so a save with no entry does not happen.
func (s *Service) PutSettings(ctx context.Context, req *PutRequest) (Settings, error) {
	out, err := s.saveChecked(ctx, req)
	if err != nil && errors.Is(err, runner.ErrInvalid) {
		field := FieldBody
		if fe, ok := errors.AsType[*runner.FieldError](err); ok && fe != nil {
			field = fe.Field()
		}

		// The check refused the save before any write, so the store wrote no
		// entry. The entry names the field and holds no value.
		s.RecordRefusedSave(ctx, req.Pool, &req.Entry, field)
	}

	return out, err
}

// The fields that the entry of a refused save may name. The handler and the
// service pick one of these. A field that is not in the list is written as
// FieldOther, so an entry never holds text of a request.
const (
	// FieldBody names a refusal of the body: its text, its size or its shape.
	FieldBody = "body"
	// FieldContentType names a refusal of the content type.
	FieldContentType = "contentType"
	// FieldIfMatch names a refusal of the If-Match header.
	FieldIfMatch = "ifMatch"
	// FieldOther names a refusal of a field that the list does not hold.
	FieldOther = "other"
)

// refusableField reports whether field is in the allowlist of the field
// names of a refused save.
func refusableField(field string) bool {
	switch field {
	case FieldBody, FieldContentType, FieldIfMatch, "allowedRanges", "upstreamProxy", "upstreamCredential",
		"upstreamCredential.username", "upstreamCredential.password":
		return true
	default:
		return false
	}
}

// RecordRefusedSave writes one denied audit entry for a save of the proxy
// settings of pool that a check refused. entry is the entry of the caller, as
// in PutRequest. The entry names the field and holds no value of the request.
// It returns nothing: the refusal stays when the append fails, and the log
// line then holds the field only.
//
// Defense in depth: the handler and the service each call it for the refusals
// that they make, so a new caller of PutSettings gets the entry too.
func (s *Service) RecordRefusedSave(ctx context.Context, pool runner.Pool, entry *audit.Entry, field string) {
	if !refusableField(field) {
		field = FieldOther
	}

	rule := runner.AuditRules()[runner.EventPoolProxySettingsChanged]

	e := *entry
	e.At = s.now().UTC()
	e.Namespace = pool.Namespace
	e.Action = string(rule.Action)
	e.Kind = rule.Kind
	e.Outcome = audit.OutcomeDenied
	e.Reason = ReasonSettingsInvalid
	e.ObjectID = pool.ID
	e.Changes = append(slices.Clone(entry.Changes),
		change(changeEvent, string(runner.EventPoolProxySettingsChanged)),
		change("reason", ReasonSettingsInvalid),
		change("field", field),
	)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalTimeout)
	defer cancel()

	if err := s.append(ctx, pool.Namespace, e); err != nil {
		s.logger.WarnContext(ctx, "audit entry of a refused proxy settings save not written",
			slog.String("field", field), slog.String("error", err.Error()))
	}
}

// Assignment returns the proxy assignment of the proxy session of req: the
// rendered joined proxy rules of the unit of the claim of the session, the
// ranges and the upstream URL of the pool. It reads the claim from the
// session, never from the request. It returns ErrWrongSessionKind for a
// session of another kind, runner.ErrClaimLost for a claim that is not live,
// ErrRulesNotRenderable for a rule with a template that has no value, and
// runner.ErrIsolation for a unit with proxy rules on a runner that cannot keep
// them. A refusal and a success each write an audit entry.
func (s *Service) Assignment(ctx context.Context, req *AssignmentRequest) (Assignment, error) {
	claim, err := s.check(ctx, &req.SessionRequest)
	if err != nil {
		return Assignment{}, err
	}

	settings, err := s.Settings(ctx, req.Pool)
	if err != nil {
		return Assignment{}, err
	}

	stored, err := s.placedRules(ctx, &req.SessionRequest, claim, settings.AllowedRanges)
	if err != nil {
		return Assignment{}, err
	}

	rendered, rules, err := s.render(ctx, claim, stored)
	if err != nil {
		s.refuse(ctx, &req.SessionRequest, claim.job.ID, ReasonRulesNotRenderable)

		return Assignment{}, err
	}

	out := Assignment{
		Namespace: claim.unit.Namespace(), Unit: claim.unit.String(), Operation: claim.operation, Rules: rules,
		RulesDigest: "sha256:" + rendered.Digest(), ServerHost: req.ServerHost, AllowedRanges: settings.AllowedRanges,
		UpstreamURL: settings.UpstreamURL,
	}

	e := s.sessionEntry(&req.SessionRequest, runner.EventProxySessionOpened, claim)
	e.Changes = append(e.Changes,
		change("unitID", claim.unit.UnitID()),
		change("rulesDigest", out.RulesDigest),
		change("ruleCount", strconv.Itoa(len(rules))),
		change("upstreamSet", strconv.FormatBool(settings.UpstreamURL != "")),
	)

	if appendErr := s.append(ctx, req.Pool.Namespace, e); appendErr != nil {
		return Assignment{}, appendErr
	}

	return out, nil
}

// Credential returns the upstream credential of the pool of the proxy
// session of req, once for each call. It returns ErrWrongSessionKind for a
// session of another kind, runner.ErrClaimLost for a claim that is not live,
// job.ErrCanceled for a job that a cancel stops, runner.ErrIsolation for a
// unit with proxy rules on a runner that cannot keep them, ErrNoUpstream for a
// unit with no proxy rule and for a pool with no upstream proxy or no
// credential, and
// ErrUnseal for a credential that does not unseal. Each call writes an audit
// entry of the kind reveal, and a refusal writes a denied entry. No error and
// no entry holds the credential or the upstream URL.
func (s *Service) Credential(ctx context.Context, req *SessionRequest) (Credential, error) {
	claim, err := s.check(ctx, req)
	if err != nil {
		return Credential{}, err
	}

	settings, err := s.Settings(ctx, req.Pool)
	if err != nil {
		return Credential{}, err
	}

	rules, err := s.placedRules(ctx, req, claim, settings.AllowedRanges)
	if err != nil {
		return Credential{}, err
	}

	// Only a job proxy uses the credential, and a claim of a unit with no proxy
	// rule has none. The answer is the one of a pool with no upstream proxy, so
	// that such a claim runs. The audit entry holds the real reason.
	if !rules.any() {
		s.refuse(ctx, req, claim.job.ID, ReasonNoProxyRules)

		return Credential{}, ErrNoUpstream
	}

	rec, found, err := s.record(ctx, req.Pool.ID)
	if err != nil {
		return Credential{}, err
	}

	if !found || len(rec.Credential) == 0 || rec.Settings.UpstreamURL() == "" {
		s.refuse(ctx, req, claim.job.ID, ReasonNoUpstream)

		return Credential{}, ErrNoUpstream
	}

	cred, err := s.unseal(ctx, req.Pool, rec.Credential)
	if err != nil {
		s.refuse(ctx, req, claim.job.ID, ReasonUnsealFailed)

		return Credential{}, err
	}

	e := s.sessionEntry(req, runner.EventProxyCredentialIssued, claim)
	e.Kind = audit.KindReveal
	e.Changes = append(e.Changes, change("pool", req.Pool.ID), change("session", req.Session.ID))

	// Fail closed: a reveal with no record does not happen.
	if appendErr := s.append(ctx, req.Pool.Namespace, e); appendErr != nil {
		return Credential{}, appendErr
	}

	return cred, nil
}

// CheckHandoff checks a request for the proxy handoff token of the claim that
// req.Session names. It returns runner.ErrIsolation for a unit with proxy rules on a
// runner that cannot keep them, and writes a denied entry. req.Session has no ID,
// because no session is open yet.
//
// Defense in depth: Assignment and Credential check the same. This check stays so
// that such a runner never gets a token. It does not rely on them.
func (s *Service) CheckHandoff(ctx context.Context, req *SessionRequest) error {
	claim, err := s.check(ctx, req)
	if err != nil {
		return err
	}

	settings, err := s.Settings(ctx, req.Pool)
	if err != nil {
		return err
	}

	_, err = s.placedRules(ctx, req, claim, settings.AllowedRanges)

	return err
}

// saveChecked is PutSettings with no entry for a refusal of the checks.
func (s *Service) saveChecked(ctx context.Context, req *PutRequest) (Settings, error) {
	settings, err := runner.NewProxySettings(req.AllowedRanges, req.UpstreamURL)
	if err != nil {
		return Settings{}, fmt.Errorf("save proxy settings: %w", err)
	}

	sealed, err := s.sealChange(ctx, req.Pool, req.Credential)
	if err != nil {
		return Settings{}, err
	}

	writable, err := s.namespaces.WritableHere(ctx, req.Pool.Namespace)
	if err != nil {
		return Settings{}, fmt.Errorf("save proxy settings: %w", err)
	}

	for range maxRetries {
		stored, putErr := s.saveOnce(ctx, req, writable.Fence(), settings, sealed)

		switch {
		case putErr == nil:
			return settingsOf(stored, SourceSet), nil
		case errors.Is(putErr, runner.ErrConflict) && req.IfMatch == "":
			// Another save came between the read and the write. With no
			// If-Match, the last write wins: read the version again.
			continue
		default:
			return Settings{}, fmt.Errorf("save proxy settings: %w", putErr)
		}
	}

	return Settings{}, fmt.Errorf("save proxy settings: %w", runner.ErrConflict)
}

// saveOnce reads the stored settings of req.Pool, checks req.IfMatch, and
// writes the next record with its audit entry.
func (s *Service) saveOnce(
	ctx context.Context, req *PutRequest, fence namespace.Fence, settings runner.ProxySettings, sealed []byte,
) (runner.ProxySettingsRecord, error) {
	current, _, err := s.record(ctx, req.Pool.ID)
	if err != nil {
		return runner.ProxySettingsRecord{}, err
	}

	if req.IfMatch != "" && req.IfMatch != strconv.FormatInt(current.Version, 10) {
		return runner.ProxySettingsRecord{}, runner.ErrConflict
	}

	next := runner.ProxySettingsRecord{
		Settings: settings, Credential: current.Credential, Version: current.Version,
		UpdatedBy: req.Entry.Subject, UpdatedAt: s.now().UTC().Truncate(time.Millisecond),
	}

	if req.Credential.Present {
		next.Credential = sealed
	}

	// A write-only credential is for one endpoint. A save that moves the
	// upstream proxy and names no credential must not send the stored one to
	// the new endpoint, so it clears it. The audit entry says why. Defense in
	// depth: the store refuses the same write; this clearing does not rely on it.
	if !req.Credential.Present && len(current.Credential) != 0 &&
		runner.UpstreamEndpointChanged(current.Settings.UpstreamURL(), settings.UpstreamURL()) {
		next.Credential = nil
	}

	// Fail closed: a credential with no upstream proxy has no use, so the save
	// refuses it and keeps the credential out of the row.
	if len(next.Credential) != 0 && settings.UpstreamURL() == "" {
		return runner.ProxySettingsRecord{}, runner.NewFieldError(
			"upstreamCredential",
			"set upstreamProxy, or remove the credential.",
		)
	}

	return s.settings.SetProxySettings(ctx, fence, req.Pool.ID, next, s.settingsEntry(req, &current, &next))
}

// sessionClaim is the claim of a proxy session, as the service read it.
type sessionClaim struct {
	op        durable.Operation
	record    runner.ClaimRecord
	job       job.Job
	unit      identity.Object
	operation jobproxy.Operation
}

// check checks the kind of the session and that its claim is live, and
// returns the claim. A refusal writes a denied entry.
func (s *Service) check(ctx context.Context, req *SessionRequest) (*sessionClaim, error) {
	// Defense in depth: the route wrapper checks the kind of the session too;
	// this check stays so that a new caller cannot give a launcher session the
	// rules or the credential.
	if req.Session.Kind != runner.SessionKindProxy {
		s.refuse(ctx, req, "", ReasonWrongSessionKind)

		return nil, ErrWrongSessionKind
	}

	claim, reason, err := s.claimOf(ctx, req)
	if reason != "" {
		// A refusal of the claim writes a denied entry. A read error of a
		// store has no reason and writes none.
		s.refuse(ctx, req, "", reason)
	}

	return claim, err
}

// claimOf reads the live claim of the session of req, its job and its unit.
// For a refusal it returns the fixed reason of the denied entry too; for a
// read error of a store the reason is empty.
func (s *Service) claimOf(ctx context.Context, req *SessionRequest) (*sessionClaim, string, error) {
	var none *sessionClaim

	sess := &req.Session

	op, err := s.operations.Get(ctx, durable.ID(sess.Operation))
	if errors.Is(err, durable.ErrNotFound) {
		return none, ReasonClaimLost, runner.ErrClaimLost
	}

	if err != nil {
		return none, "", fmt.Errorf("get operation: %w", err)
	}

	// Defense in depth: the session check of the route reads the claim too;
	// this check stays so that a session of an ended claim never gets the rules
	// or the credential.
	if op.State != durable.StateRunning || op.Claim.Owner != sess.Runner || op.Claim.Token != sess.Token {
		return none, ReasonClaimLost, runner.ErrClaimLost
	}

	rec, err := s.claims.LookupClaim(ctx, op.Claim)
	if err != nil {
		return none, "", fmt.Errorf("look up claim: %w", err)
	}

	if rec.Job == "" {
		return none, ReasonNoProxyOperation, fmt.Errorf(
			"%w: the claim of a sweep has no proxy session",
			runner.ErrInvalid,
		)
	}

	j, err := s.jobs.Get(ctx, job.ID(rec.Job))
	if err != nil {
		return none, "", fmt.Errorf("get job: %w", err)
	}

	operation, reason, err := operationOf(req, &op, &j)
	if err != nil {
		return none, reason, err
	}

	return &sessionClaim{op: op, record: rec, job: j, unit: j.Spec.Unit, operation: operation}, "", nil
}

// operationOf checks that a proxy session of the job j may go on, and returns the
// operation of its proxy rules. For a refusal it returns the fixed reason too.
func operationOf(req *SessionRequest, op *durable.Operation, j *job.Job) (jobproxy.Operation, string, error) {
	// A canceled job starts nothing new, so its proxy gets no rules and no
	// credential. The operation holds the cancel of its claim, and the job holds
	// its state. Each one alone refuses.
	if op.CancelRequested || j.State == job.StateCanceling {
		return "", ReasonCanceled, fmt.Errorf("%w: a proxy session gets nothing new", job.ErrCanceled)
	}

	unit := j.Spec.Unit

	// Fail closed: a job of another namespace than the pool, or with no stable
	// unit ID, gets no rules.
	if unit.Namespace() != req.Pool.Namespace || unit.UnitID() == "" {
		return "", ReasonNotJobOfPool, fmt.Errorf("%w: the job is not a job of the pool", runner.ErrNotFound)
	}

	operation := jobproxy.Operation(j.Spec.Operation)
	if !operation.Valid() {
		return "", ReasonNoProxyOperation, fmt.Errorf("%w: the job has no proxy operation", runner.ErrInvalid)
	}

	return operation, "", nil
}

// claimRules are the stored proxy rules of the unit of a claim, from one read.
type claimRules struct {
	// sets are the rule set of the namespace and the one of the unit.
	sets []jobproxy.RuleSet
	// scopes is the scope of each rule, by the ID of the rule.
	scopes map[string]string
}

// any reports whether there is a rule, for any operation.
func (r *claimRules) any() bool { return len(r.scopes) != 0 }

// placedRules reads the proxy rules of the unit of claim, and refuses a claim with
// rules whose runner has an isolation kind that cannot keep them. Such a runner has no
// kernel boundary between a step and the job proxy, so a step could go around the
// proxy or read its credential. The isolation is the stored one of the runner, never a
// value of the request.
//
// A caller decides everything from the rules that this method returns. A second read
// could find a rule that a person saved after the check of the isolation.
//
// Defense in depth: the coordinator refuses such a claim too. This check stays for a
// coordinator that does not. It does not rely on the coordinator.
func (s *Service) placedRules(
	ctx context.Context, req *SessionRequest, claim *sessionClaim, ranges []string,
) (*claimRules, error) {
	rules, err := s.readRules(ctx, claim, ranges)
	if err != nil {
		if errors.Is(err, ErrRulesNotRenderable) || errors.Is(err, runner.ErrInvalid) {
			s.refuse(ctx, req, claim.job.ID, ReasonRulesNotRenderable)
		}

		return nil, err
	}

	if !rules.any() {
		return rules, nil
	}

	keeps, err := s.keepsRules(ctx, req.Session.Runner)
	if err != nil {
		return nil, err
	}

	if !keeps {
		s.refuse(ctx, req, claim.job.ID, ReasonIsolation)

		return nil, fmt.Errorf("%w: %s", runner.ErrIsolation, claim.unit)
	}

	// No authorized, pinned profile documents are available for this claim yet.
	if err := CheckProxyExports(rules.sets, nil); err != nil {
		s.refuse(ctx, req, claim.job.ID, ReasonRulesNotRenderable)

		return nil, fmt.Errorf("%w: %w", ErrRulesNotRenderable, err)
	}

	return rules, nil
}

// keepsRules reports whether the isolation kind of the runner id can keep proxy
// rules. The kinds are an allowlist: an unknown kind keeps none.
func (s *Service) keepsRules(ctx context.Context, id string) (bool, error) {
	rn, err := s.runners.Runner(ctx, id)
	if err != nil {
		return false, fmt.Errorf("select runner: %w", err)
	}

	return slices.Contains([]runner.Isolation{
		runner.IsolationKubernetes, runner.IsolationFirecracker, runner.IsolationGVisor,
	}, rn.Isolation), nil
}

// readRules reads the proxy rule sets of the namespace and of the unit of claim, each
// one time.
func (s *Service) readRules(ctx context.Context, claim *sessionClaim, ranges []string) (*claimRules, error) {
	allowed, err := egress.ParseAllowedRanges(ranges)
	if err != nil {
		return nil, fmt.Errorf("%w: the ranges of the pool: %w", runner.ErrInvalid, err)
	}

	ns := claim.unit.Namespace()
	out := &claimRules{sets: nil, scopes: map[string]string{}}

	for _, sc := range []struct {
		label string
		scope rulestore.Scope
	}{
		{"namespace", rulestore.Scope{Namespace: ns, UnitID: ""}},
		{"unit", rulestore.Scope{Namespace: ns, UnitID: claim.unit.UnitID()}},
	} {
		set, found, readErr := s.ruleSet(ctx, sc.scope, allowed)
		if readErr != nil {
			return nil, readErr
		}

		if !found {
			continue
		}

		// The map is exact only for unique IDs. jobproxy.Join in render refuses an
		// ID that two scopes use, so no answer is built from a map in which a
		// later scope took the ID of an earlier one.
		for i := range set.Rules {
			out.scopes[set.Rules[i].ID] = sc.label
		}

		out.sets = append(out.sets, set)
	}

	return out, nil
}

// render joins the proxy rule sets of stored and renders them with the variables of the
// claim. A template with no value fails with ErrRulesNotRenderable.
func (s *Service) render(
	ctx context.Context, claim *sessionClaim, stored *claimRules,
) (jobproxy.Rendered, []Rule, error) {
	joined, err := jobproxy.Join(stored.sets...)
	if err != nil {
		return jobproxy.Rendered{}, nil, fmt.Errorf("%w: %s", ErrRulesNotRenderable, ReasonRulesNotRenderable)
	}

	vars, err := s.varsOf(ctx, claim)
	if err != nil {
		return jobproxy.Rendered{}, nil, err
	}

	rendered, err := jobproxy.Render(joined, vars)
	if err != nil {
		// The error of Render names the rule and the variable. The answer holds
		// the fixed reason only.
		return jobproxy.Rendered{}, nil, fmt.Errorf("%w: %s", ErrRulesNotRenderable, ReasonRulesNotRenderable)
	}

	rules := rendered.Rules()
	out := make([]Rule, 0, len(rules))

	for i := range rules {
		out = append(out, Rule{Scope: stored.scopes[rules[i].ID], RenderedRule: rules[i]})
	}

	return rendered, out, nil
}

// ruleSet returns the parsed proxy rule set of scope, and false for a scope
// with no set.
func (s *Service) ruleSet(
	ctx context.Context, scope rulestore.Scope, allowed []netip.Prefix,
) (jobproxy.RuleSet, bool, error) {
	stored, err := s.rules.Get(ctx, scope)
	if errors.Is(err, rulestore.ErrNotFound) {
		return jobproxy.RuleSet{Rules: nil}, false, nil
	}

	// The store parses the document too, and refuses a damaged one.
	if errors.Is(err, jobproxy.ErrInvalid) {
		return jobproxy.RuleSet{}, false, fmt.Errorf("%w: %s", ErrRulesNotRenderable, ReasonRulesNotRenderable)
	}

	if err != nil {
		return jobproxy.RuleSet{}, false, fmt.Errorf("read proxy rule set: %w", err)
	}

	// Defense in depth: the store parsed the document at the save. This check
	// stays so that a stored document never reaches a proxy unchecked.
	set, err := jobproxy.Parse(stored.Document, allowed...)
	if err != nil {
		return jobproxy.RuleSet{}, false, fmt.Errorf("%w: %s", ErrRulesNotRenderable, ReasonRulesNotRenderable)
	}

	return set, true, nil
}

// varsOf returns the variables of the job of claim before the job starts:
// the unit, its labels and the operation. The inputs and the profiles have no
// value yet, so a template that needs one does not render.
func (s *Service) varsOf(ctx context.Context, claim *sessionClaim) (jobproxy.Vars, error) {
	unit := claim.unit

	entry, err := s.units.GetUnit(ctx, unit.UnitID())
	if err != nil {
		return jobproxy.Vars{}, fmt.Errorf("find unit: %w", err)
	}

	// Defense in depth: the inventory finds a unit by its ID alone. A unit of
	// another namespace gives no labels to this claim.
	if entry.Namespace != unit.Namespace() {
		return jobproxy.Vars{}, fmt.Errorf("find unit: %w", inventory.ErrUnitNotFound)
	}

	// The name comes from the inventory: the job keeps the name from its start, and
	// after a rename another unit can have that name.
	return jobproxy.Vars{
		Tool: unit.Tool(), Namespace: unit.Namespace().String(), Name: entry.Name, Labels: entry.Labels,
		Operation: claim.operation, Inputs: nil, Profiles: nil,
	}, nil
}

// record returns the stored settings of the pool poolID, and false for a pool
// with no row.
func (s *Service) record(ctx context.Context, poolID string) (runner.ProxySettingsRecord, bool, error) {
	rec, err := s.settings.ProxySettings(ctx, poolID)
	if errors.Is(err, runner.ErrNotFound) {
		return runner.ProxySettingsRecord{
			Settings: runner.ProxySettings{}, Credential: nil, Version: 0, UpdatedBy: "", UpdatedAt: time.Time{},
		}, false, nil
	}

	if err != nil {
		return runner.ProxySettingsRecord{}, false, fmt.Errorf("read proxy settings: %w", err)
	}

	return rec, true, nil
}

// settingsOf returns the effective settings of rec with the source.
func settingsOf(rec runner.ProxySettingsRecord, source string) Settings {
	ranges := rec.Settings.AllowedRanges()
	if ranges == nil {
		ranges = []string{}
	}

	return Settings{
		AllowedRanges: ranges, UpstreamURL: rec.Settings.UpstreamURL(), CredentialSet: len(rec.Credential) != 0,
		Source: source, Version: rec.Version, UpdatedBy: rec.UpdatedBy, UpdatedAt: rec.UpdatedAt,
	}
}

// scopeOf returns the seal scope of the credential of pool: the namespace of
// the pool and its stable ID. A credential of one pool does not unseal under
// another pool.
func scopeOf(pool runner.Pool) (secret.Scope, error) {
	scope, err := secret.NewScope(pool.Namespace, pool.ID)
	if err != nil {
		return secret.Scope{}, fmt.Errorf("%w: the seal scope of the pool", runner.ErrInvalid)
	}

	return scope, nil
}

// sealChange checks and seals the credential of change, and returns nil for
// no credential.
func (s *Service) sealChange(ctx context.Context, pool runner.Pool, change CredentialChange) ([]byte, error) {
	if !change.Present || change.Value == nil {
		return nil, nil
	}

	if err := checkCredential(change.Value); err != nil {
		return nil, err
	}

	plain, err := json.Marshal(map[string]string{
		credentialUser: change.Value.Username, credentialPass: change.Value.Password,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: the credential", runner.ErrInvalid)
	}

	if sizeErr := CheckSealedSize(plain); sizeErr != nil {
		return nil, sizeErr
	}

	scope, err := scopeOf(pool)
	if err != nil {
		return nil, err
	}

	sealed, err := s.secrets.Encrypt(ctx, scope, [][]byte{plain})
	if err != nil || len(sealed) != 1 {
		// The answer holds a fixed text only.
		return nil, ErrSeal
	}

	return sealed[0], nil
}

// CheckSealedSize is the size check of the sealed form of a credential, before
// the seal. It refuses a sealed form that is longer than maxSealedPlainBytes,
// and so keeps the size of the value that the secret service allocates
// bounded.
//
// Defense in depth: the body limit of the route (16 KiB) and checkCredential
// (user name and password lengths) bound the value too; this check stays so
// that a new caller or a change of those limits cannot skip the bound. It
// does not rely on either of them.
func CheckSealedSize(plain []byte) error {
	if len(plain) > maxSealedPlainBytes {
		return fmt.Errorf("%w: the credential is longer than %d bytes", runner.ErrInvalid, maxSealedPlainBytes)
	}

	return nil
}

// Keys of the sealed form of the credential: a JSON object with the user name
// and the password.
const (
	credentialUser = "username"
	credentialPass = "password"
)

// unseal opens the sealed credential of pool.
func (s *Service) unseal(ctx context.Context, pool runner.Pool, sealed []byte) (Credential, error) {
	scope, err := scopeOf(pool)
	if err != nil {
		return Credential{}, err
	}

	plain, err := s.secrets.Decrypt(ctx, scope, [][]byte{sealed})
	if err != nil || len(plain) != 1 {
		return Credential{}, ErrUnseal
	}

	var fields map[string]string
	if err = json.Unmarshal(plain[0], &fields); err != nil || len(fields) != 2 {
		return Credential{}, ErrUnseal
	}

	cred := Credential{Username: fields[credentialUser], Password: fields[credentialPass]}

	// Defense in depth: the save checks the credential. This check stays so
	// that a row from a restore or another version never reaches a proxy
	// unchecked.
	if err = checkCredential(&cred); err != nil {
		return Credential{}, ErrUnseal
	}

	return cred, nil
}

// checkCredential checks the user name and the password of c. The errors
// never repeat a value.
func checkCredential(c *Credential) error {
	switch {
	case c.Username == "" || len(c.Username) > MaxUsernameBytes:
		return runner.NewFieldRangeError("upstreamCredential.username", "bytes", 1, MaxUsernameBytes)
	case len(c.Password) > MaxPasswordBytes:
		return runner.NewFieldRangeError("upstreamCredential.password", "bytes", 0, MaxPasswordBytes)
	case !utf8.ValidString(c.Username) || !utf8.ValidString(c.Password):
		return runner.NewFieldError("upstreamCredential", "use valid UTF-8 text for the user name and the password.")
	case strings.Contains(c.Username, ":"):
		return runner.NewFieldError("upstreamCredential.username", "use a user name with no colon.")
	case strings.ContainsFunc(c.Username+c.Password, ident.IsHiddenRune):
		return runner.NewFieldError("upstreamCredential", "do not use a control, format or separator character.")
	}

	return nil
}

// settingsEntry returns the audit entry of a save. It holds the old and the
// new ranges and versions, whether the upstream URL changed and whether the
// credential changed. It never holds the URL, the credential or a hash or any
// other value that a reader can use to confirm a guess of them: the revision
// counter marks each change.
func (s *Service) settingsEntry(req *PutRequest, old, next *runner.ProxySettingsRecord) audit.Entry {
	rule := runner.AuditRules()[runner.EventPoolProxySettingsChanged]

	oldRanges := strings.Join(old.Settings.AllowedRanges(), ",")
	oldVersion := strconv.FormatInt(old.Version, 10)

	// The save cleared the credential when it named none, the pool had one and
	// the row has none now.
	cleared := !req.Credential.Present && len(old.Credential) != 0 && len(next.Credential) == 0

	e := req.Entry
	e.At = next.UpdatedAt
	e.Namespace = req.Pool.Namespace
	e.Action = string(rule.Action)
	e.Kind = rule.Kind
	e.ObjectID = req.Pool.ID
	e.Changes = append(slices.Clone(req.Entry.Changes),
		change(changeEvent, string(runner.EventPoolProxySettingsChanged)),
		change("pool", req.Pool.ID),
		audit.Change{
			Key: "allowedRanges", Old: &oldRanges, New: strings.Join(next.Settings.AllowedRanges(), ","),
			Layer: "", TakesEffect: "",
		},
		change("upstreamURLChanged", strconv.FormatBool(old.Settings.UpstreamURL() != next.Settings.UpstreamURL())),
		change("credentialChanged", strconv.FormatBool(req.Credential.Present || cleared)),
		audit.Change{
			Key: "version", Old: &oldVersion, New: strconv.FormatInt(old.Version+1, 10), Layer: "", TakesEffect: "",
		},
	)

	if cleared {
		e.Changes = append(e.Changes,
			change("credentialCleared", "true"),
			change("reason", ReasonUpstreamEndpointChanged),
		)
	}

	return e
}

// sessionEntry returns the audit entry of event for the session of req and
// its claim.
func (s *Service) sessionEntry(req *SessionRequest, event runner.Event, claim *sessionClaim) audit.Entry {
	rule := runner.AuditRules()[event]

	e := req.Entry
	e.At = s.now().UTC()
	e.Namespace = req.Pool.Namespace
	e.Action = string(rule.Action)
	e.Kind = rule.Kind
	e.Outcome = audit.OutcomeSuccess
	e.JobID = string(claim.job.ID)
	e.Changes = append(slices.Clone(req.Entry.Changes),
		change(changeEvent, string(event)),
		change("phase", strconv.Itoa(claim.record.Phase)),
		change("claim", string(claim.op.ID)),
	)

	return e
}

// refuse writes the denied entry of a refusal of the session of req with the
// fixed reason. It returns nothing: the refusal stays when the append fails.
func (s *Service) refuse(ctx context.Context, req *SessionRequest, jobID job.ID, reason string) {
	rule := runner.AuditRules()[runner.EventHandoffRefused]

	e := req.Entry
	e.At = s.now().UTC()
	e.Namespace = req.Pool.Namespace
	e.Action = string(rule.Action)
	e.Kind = rule.Kind
	e.Outcome = audit.OutcomeDenied
	e.Reason = reason
	e.JobID = string(jobID)
	e.Changes = append(slices.Clone(req.Entry.Changes),
		change(changeEvent, string(runner.EventHandoffRefused)),
		change("reason", reason),
		change("kind", string(req.Session.Kind)),
	)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalTimeout)
	defer cancel()

	if err := s.append(ctx, req.Pool.Namespace, e); err != nil {
		// The record holds the fixed reason, never the session ID or a value
		// of the request.
		s.logger.WarnContext(ctx, "audit entry of a proxy session refusal not written",
			slog.String("reason", reason))
	}
}

// refusalTimeout bounds the append of a denied entry after the request ends.
const refusalTimeout = 5 * time.Second

// append writes e in the namespace ns with its current fence.
func (s *Service) append(ctx context.Context, ns namespace.Name, e audit.Entry) error {
	writable, err := s.namespaces.WritableHere(ctx, ns)
	if err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	if _, err = s.audit.Append(ctx, writable.Fence(), e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// change returns a change with no old value.
func change(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}
