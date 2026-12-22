package localusersvc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Audit actions of the lockout by name.
const (
	ActionNameLocked   = authgate.ActionNameLocked
	ActionNameUnlocked = "sign-in.name-unlocked"
	// ActionNameLockEnded is the action of the entry of the end of a lock by
	// time.
	ActionNameLockEnded = authgate.ActionNameLockEnded
	// ActionNameLocksRead is the action of the denied entry of a refused
	// read of the counts of a name. A read that passes writes no entry.
	ActionNameLocksRead = "sign-in.name-locks-read"
	// ActionNameCountsKept is the action of the failure entry of a good
	// current password whose counts could not be cleared.
	ActionNameCountsKept = "sign-in.name-counts-kept"
)

// ReasonNameLocked is the reason of a refused sign-in or a refused current
// password while the name is locked.
const ReasonNameLocked = "user name locked after failed attempts"

// unknownSource is the sub-key of a request whose source address does not
// parse. Such requests share one count, which is the safe direction.
const unknownSource = "unknown"

// Prefix lengths of the source of a name count, in bits: a whole IPv4
// address, and the /64 of an IPv6 address.
const (
	ipv4Prefix = 32
	ipv6Prefix = 64
)

// LockRuleSet is the effective set of rules of the lockout by name, as the
// server applies it to each attempt of a password sign-in and to each check
// of the current password.
type LockRuleSet struct {
	// Password is the rule of the count of one name from one source prefix.
	Password authgate.LockRule
	// PasswordName is the rule of the count of one name from every source.
	PasswordName authgate.LockRule
	// IPv4PrefixBits and IPv6PrefixBits are the lengths of the source prefix
	// of the count of Password, in bits.
	IPv4PrefixBits int
	IPv6PrefixBits int
}

// Rules returns the effective rules of the lockout by name. The server counts
// each failure under these rules, and the policy route shows them.
func Rules() LockRuleSet {
	return LockRuleSet{
		Password: authgate.PasswordRule(), PasswordName: authgate.PasswordNameRule(),
		IPv4PrefixBits: ipv4Prefix, IPv6PrefixBits: ipv6Prefix,
	}
}

// keyLength is the length of the key of the digests of the names.
const keyLength = 32

// NameKeys reads the key of the digests of the user names in the lock
// counts. Every instance on one database reads the same key. Both SQL
// adapters meet it.
type NameKeys interface {
	// NameLockKey returns the key: 32 bytes.
	NameLockKey(ctx context.Context) ([]byte, error)
}

// SourcePrefix returns the sub-key of the count of a name for the source
// address addr: the IPv4 address, or the /64 of an IPv6 address. An address
// that does not parse returns one shared sub-key.
func SourcePrefix(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return unknownSource
	}

	// The lengths come from Rules, so the rules that the policy route shows
	// are the lengths that this function applies.
	rules := Rules()

	ip = ip.Unmap()
	if ip.Is4() {
		prefix, prefixErr := ip.Prefix(rules.IPv4PrefixBits)
		if prefixErr != nil {
			return unknownSource
		}

		return prefix.Addr().String()
	}

	prefix, err := ip.WithZone("").Prefix(rules.IPv6PrefixBits)
	if err != nil {
		return unknownSource
	}

	return prefix.String()
}

// nameDigest returns the name of the count of the folded user name: an
// HMAC-SHA-256 under the key of the installation, in hexadecimal. So the
// table of the counts holds no user name, and an unknown name counts as a
// known one does.
func (s *Service) nameDigest(ctx context.Context, folded string) (string, error) {
	key, err := s.keys.NameLockKey(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: read the key of the names: %w", localuser.ErrUnavailable, err)
	}

	// Defense in depth: the store checks the length of the key too. This
	// check stays so that a store of another version never gives a short key.
	if len(key) != keyLength {
		return "", fmt.Errorf("%w: the key of the names has %d bytes", localuser.ErrUnavailable, len(key))
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(folded))

	return hex.EncodeToString(mac.Sum(nil)), nil
}

// lockKeys are the keys of the counts of one attempt: the digest of the name
// and the source prefix.
type lockKeys struct {
	name string
	sub  string
}

// countFailure adds the failure of an attempt to the count of the name from
// the source prefix and to the count of the name from every source, before
// the compare of the password. It returns an error that wraps
// authgate.ErrNameLocked while a lock holds, and ErrUnavailable when a count
// cannot be written: the caller refuses the attempt in both cases.
//
// The store appends the audit entry and the alert of a new lock, and the
// audit entry of the end of an earlier lock, in the transaction of the add.
// If a record cannot be appended, the add fails and the count does not
// change: the lock never exists without its record. The service logs that
// error and returns it.
func (s *Service) countFailure(ctx context.Context, base audit.Entry, object string, k lockKeys) error {
	effective := Rules()

	rules := []struct {
		rule  authgate.LockRule
		scope string
		sub   string
	}{
		{scope: authgate.ScopePassword, sub: k.sub, rule: effective.Password},
		{scope: authgate.ScopePasswordName, sub: "", rule: effective.PasswordName},
	}

	for _, r := range rules {
		_, err := s.locks.AddNameFailure(ctx, authgate.NameFailure{
			Events: s.lockEvents(base, object), Scope: r.scope, Name: k.name, Sub: r.sub, Rule: r.rule,
		})
		if errors.Is(err, authgate.ErrNameLocked) {
			return err
		}

		if err != nil {
			s.log.LogAttrs(ctx, slog.LevelError, "local users: could not write the count of a name",
				slog.String("scope", r.scope), slog.String("object", object), slog.String("error", err.Error()))

			return fmt.Errorf("%w: count the failure of the name: %w", localuser.ErrUnavailable, err)
		}
	}

	return nil
}

// lockEvents returns the events of one add: the entries of a new lock and of
// the end of a lock, and the alert of a new lock to the administrators. The
// alert is readable only with the action to manage the notifications of the
// installation.
func (s *Service) lockEvents(base audit.Entry, object string) *authgate.LockEvents {
	at := s.Now()

	return &authgate.LockEvents{
		Locked: s.entry(base, authgate.ActionNameLocked, object, audit.OutcomeSuccess, ""),
		Ended:  s.entry(base, authgate.ActionNameLockEnded, object, audit.OutcomeSuccess, ""),
		Alert: notify.Notification{
			ID: ident.NewID(notify.IDPrefix), Type: notify.SignInLocked, Scope: notify.ServerScope(),
			Object: notify.NotificationsObject(notify.ServerScope()), ObjectID: "", Subject: history.ServerSubject,
			Agent: "", Severity: notify.SeverityWarning, Summary: "", Links: nil, Attributes: nil,
			Recipients: []notify.Recipient{{Principal: "", Group: "", Admins: true}},
			DedupeKey:  "", At: at, Sequence: 0,
		},
	}
}

// ClearLocks clears the counts of a full sign-in: the count of the name from
// its source prefix and the count of the name from every source. The HTTP
// adapter calls it after the commit of the session. A failed clear leaves
// the counts, which is the safe direction, and returns the error.
func (s *Service) ClearLocks(ctx context.Context, in SignedIn) error {
	if in.locks.name == "" {
		return nil
	}

	if err := s.locks.ClearNameFailures(ctx, authgate.ScopePassword, in.locks.name, in.locks.sub); err != nil {
		return fmt.Errorf("clear the count of the source: %w", err)
	}

	if err := s.locks.ClearNameFailures(ctx, authgate.ScopePasswordName, in.locks.name, ""); err != nil {
		return fmt.Errorf("clear the count of the name: %w", err)
	}

	return nil
}

// Lock is the state of one count of the name of a local user.
type Lock struct {
	LockedUntil time.Time
	Scope       string
	Source      string
	Failures    int
	Level       int
}

// Locks returns the state of each count of the name of the local user of the
// person principalID, in both scopes of the password, and the count of the
// second factors of the person, to the administrator a. It returns localuser.ErrNotFound for a person with no local
// user, and
// localuser.ErrOutsideReach when the reach of a does not cover the reach of
// the person. A refusal writes a denied audit entry.
func (s *Service) Locks(ctx context.Context, a Actor, principalID string) ([]Lock, error) {
	tg := on(ActionNameLocksRead, principal.Ref(principalID))

	u, err := s.store.UserByPrincipal(ctx, principalID)
	if err != nil {
		return nil, s.refuse(ctx, a.Entry, tg, "no local user", fmt.Errorf("read the local user: %w", err))
	}

	// Defense in depth: the route needs server:manage-sign-in too. This check
	// stays because that action does not cover the reach of the person, and
	// so that a new caller of the service cannot skip it.
	if reachErr := s.checkCallerReach(ctx, a, principalID); reachErr != nil {
		return nil, s.refuse(ctx, a.Entry, on(ActionNameLocksRead, UserObject(u.ID)), "outside the reach", reachErr)
	}

	name, err := s.nameDigest(ctx, u.UserName)
	if err != nil {
		return nil, err
	}

	var out []Lock

	for _, count := range []struct{ scope, name string }{
		{authgate.ScopePassword, name}, {authgate.ScopePasswordName, name}, {authgate.ScopeFactor, principalID},
	} {
		locks, listErr := s.locks.NameLocks(ctx, count.scope, count.name)
		if listErr != nil {
			return nil, fmt.Errorf("%w: list the counts of the name: %w", localuser.ErrUnavailable, listErr)
		}

		for _, l := range locks {
			out = append(out, Lock{
				LockedUntil: l.LockedUntil, Scope: count.scope, Source: l.Sub, Failures: l.Failures, Level: l.Level,
			})
		}
	}

	return out, nil
}

// Unlock ends every count and lock of the name of the local user of the
// person principalID, in both scopes, and the count of the second factors of
// the person. It writes one audit entry with the reason for the name and one
// for the factors. It returns how many counts it cleared, localuser.ErrReasonRequired
// for no reason, audit.ErrInvalidReason for a reason that the audit log
// refuses, localuser.ErrNotFound for a person with no local user, and
// localuser.ErrOutsideReach when the reach of a does not cover the reach of
// the person: an unlock lets more guesses reach the password of the person.
func (s *Service) Unlock(ctx context.Context, a Actor, principalID, reason string) (int64, error) {
	object := principal.Ref(principalID)

	if err := validReason(reason); err != nil {
		return 0, s.refuse(ctx, a.Entry, on(ActionNameUnlocked, object), reasonCause(err), err)
	}

	u, err := s.store.UserByPrincipal(ctx, principalID)
	if err != nil {
		return 0, s.refuse(ctx, a.Entry, on(ActionNameUnlocked, object), "no local user", err)
	}

	object = UserObject(u.ID)

	// Defense in depth: the route needs server:manage-sign-in too. This check
	// stays because that action does not cover the reach of the person, and
	// so that a new caller of the service cannot skip it.
	if reachErr := s.checkCallerReach(ctx, a, principalID); reachErr != nil {
		return 0, s.refuse(ctx, a.Entry, on(ActionNameUnlocked, object), "outside the reach", reachErr)
	}

	name, err := s.nameDigest(ctx, u.UserName)
	if err != nil {
		return 0, s.refuse(ctx, a.Entry, on(ActionNameUnlocked, object), "key cannot be read", err)
	}

	var total int64

	// The clear of the counts of one key and its entry commit in one
	// transaction of the store: a failed append clears nothing of that key. A
	// failure of the second key leaves the first one unlocked, with its entry.
	for _, key := range []struct {
		name   string
		scopes []string
	}{
		{name: name, scopes: []string{authgate.ScopePassword, authgate.ScopePasswordName}},
		{name: principalID, scopes: []string{authgate.ScopeFactor}},
	} {
		e := s.entry(a.Entry, ActionNameUnlocked, object, audit.OutcomeSuccess, reason)
		e.Changes = append(e.Changes,
			audit.Change{Key: "scopes", Old: nil, New: strings.Join(key.scopes, " "), Layer: "", TakesEffect: ""})

		n, clearErr := s.locks.ClearName(ctx, key.scopes, key.name, e)
		if clearErr != nil {
			return total, s.refuse(ctx, a.Entry, on(ActionNameUnlocked, object), "counts cannot be cleared",
				fmt.Errorf("%w: clear the counts of the name: %w", localuser.ErrUnavailable, clearErr))
		}

		total += n
	}

	return total, nil
}

// checkCallerReach returns nil only when the reach of the caller a covers the
// reach of the person with the principal ID target. The caller is the owner
// of its console session, or else the principal of the subject of its access
// token. An administrator of the identity layer holds every action on every
// object, so its reach covers each person. A caller whose principal cannot
// be found fails closed with localuser.ErrOutsideReach.
func (s *Service) checkCallerReach(ctx context.Context, a Actor, target string) error {
	if a.Admin {
		return nil
	}

	id := a.PrincipalID
	if id == "" {
		if s.subjects == nil || a.Entry.Subject == "" {
			return fmt.Errorf("%w: the caller has no principal", localuser.ErrOutsideReach)
		}

		p, err := s.subjects.GetPrincipalBySubject(ctx, a.Entry.Subject)
		if err != nil {
			return fmt.Errorf("%w: find the principal of the caller: %w", localuser.ErrOutsideReach, err)
		}

		id = p.ID
	}

	return s.checkReach(ctx, id, target)
}

// The audit entry of each batch of the prune of the name counts.
const (
	// ActionNameLocksPruned is the action of the entry of each batch of the
	// prune.
	ActionNameLocksPruned = "sign-in.name-locks-pruned"
	// NameLocksObject is the object of the entry of a prune: the counts of
	// the lockout by name.
	NameLocksObject = "name-locks"
	// ReasonNameLocksPruned is the reason of the entry of a prune.
	ReasonNameLocksPruned = "scheduled prune of the name counts whose last failure is older than the prune age, " +
		"whose lock ended and whose level is past its reset time"
)

// PruneSettings is the effective schedule of the prune of the name counts:
// the time between two runs, the age past the last failure of a count that
// can go, the most counts that one batch deletes, the longest time that one
// run starts new batches, and the pause between two batches.
type PruneSettings struct {
	Interval time.Duration
	Age      time.Duration
	// MaxRows is the most counts that one batch deletes.
	MaxRows int
	// MaxEnded is the most counts with an ended lock, that no attempt saw,
	// that one batch deletes. Each one gets an entry of the end of its lock.
	MaxEnded int
	// MaxRun is the longest time that one run starts new batches.
	MaxRun time.Duration
	// BatchPause is the time between two batches of one run.
	BatchPause time.Duration
}

// Prune returns the effective schedule of the prune of the name counts, as
// the server runs it.
func Prune() PruneSettings {
	return PruneSettings{
		Interval: authgate.NamePruneInterval, Age: authgate.NamePruneAge, MaxRows: authgate.MaxNamePruneRows,
		MaxEnded: authgate.MaxNamePruneEnded, MaxRun: authgate.NamePruneMaxRun,
		BatchPause: authgate.NamePruneBatchPause,
	}
}

// The reasons that a run of the prune stopped. A run that stops for
// PruneStopShortBatch or PruneStopTimeBound returns no error. A run that stops
// for PruneStopContext, PruneStopPauseEnded or PruneStopError returns an
// error.
const (
	// PruneStopShortBatch: a batch deleted less than its limit, so no old
	// count is left.
	PruneStopShortBatch = "short batch"
	// PruneStopTimeBound: the run reached the longest time of a run. The
	// next run continues.
	PruneStopTimeBound = "time bound"
	// PruneStopContext: the context of the run ended between two batches. The
	// run returns the error of the context.
	PruneStopContext = "context ended"
	// PruneStopPauseEnded: the pause between two batches ended before its
	// time while the context was still live. The run returns
	// ErrPrunePauseEnded.
	PruneStopPauseEnded = "pause ended early"
	// PruneStopError: a batch returned an error.
	PruneStopError = "batch error"
	// PruneStopDenied: the authorizer refused the principal of the run, or
	// could not decide. The run did no batch and returns an error.
	PruneStopDenied = "denied"
)

// pruneCauseKey is the key of the change that gives the cause of a refused
// prune in its audit entry.
const pruneCauseKey = "cause"

// Authorizer checks one action at the point of use. identity.Authorizer
// meets it; the prune needs Authorize only.
type Authorizer interface {
	Authorize(ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object) error
}

// ErrPrunePauseEnded is the error of a run that stopped because the pause
// between two batches ended before its time and the context of the run was
// still live. It is not the error of a context.
var ErrPrunePauseEnded = errors.New("localusersvc: the pause between two prune batches ended before its time")

// PruneClock is the time source of a run of the prune: the clock that sets
// the time bound, and the pause between two batches. A test injects a fake.
type PruneClock struct {
	// Now returns the current time.
	Now func() time.Time
	// Pause waits for d. It returns false when ctx ends first.
	Pause func(ctx context.Context, d time.Duration) bool
}

// NewPruneClock returns the clock of a run with the given source of time and
// a pause that uses a timer and ends with its context.
func NewPruneClock(now func() time.Time) PruneClock {
	return PruneClock{Now: now, Pause: pauseWithTimer}
}

// pauseWithTimer waits for d. It returns false when ctx ends first.
func pauseWithTimer(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// PruneResult is what one run of the prune did. The durable step of the
// schedule stores it, in JSON, as its output.
type PruneResult struct {
	// Deleted is the count of the name counts that the run deleted.
	Deleted int64 `json:"deleted"`
	// AgeSeconds is the age of the run: a count goes only when its last
	// failure is this old or older.
	AgeSeconds int64 `json:"ageSeconds"`
	// MaxRows is the most counts that one batch could delete.
	MaxRows int `json:"maxRows"`
	// Batches is the count of batches that the run did.
	Batches int `json:"batches"`
	// StopReason is why the run stopped: one of the PruneStop values.
	StopReason string `json:"stopReason"`
}

// PruneLocks runs the prune of the name counts of locks. A batch deletes at
// most the MaxRows of Prune counts whose last failure is the Age of Prune or
// older, whose lock ended and whose level is past its reset time. While a
// batch deletes its full MaxRows, more old counts may wait, so the run waits
// the BatchPause of Prune and starts another batch. So a spray of attempts
// that adds counts faster than one batch deletes them cannot grow the table
// without bound. The run stops at the first batch that deletes less
// (PruneStopShortBatch), when the MaxRun of Prune has passed since the start
// (PruneStopTimeBound). These two stops return no error: the next run
// continues. Each batch gets ctx itself, so a batch never ends in the middle
// because of the time bound. When ctx ends between two batches, the run
// stops with PruneStopContext and returns the error of ctx, wrapped. So the
// runner sees the same interruption as when ctx ends inside a batch. When the
// pause ends before its time and ctx is live, the run stops with
// PruneStopPauseEnded and returns ErrPrunePauseEnded, wrapped: it does not
// report a context that did not end. A batch that fails stops the run with
// the error and PruneStopError. The store appends the audit entry of each batch, with
// the principal of the run as the subject, the reason and the count that it deleted, in
// the transaction of the delete. So each batch has its entry, also a batch
// that deletes nothing. Deleted in the result is the sum of all batches,
// also when an error stops the run.
//
// The run acts as cfg.Principal, the principal of the purpose name-lock-prune.
// It asks cfg.Authorizer for identity.ActionServerPruneNameLocks on the
// installation before the first batch. A denial, or an answer that the
// authorizer cannot give, changes nothing: the run appends one entry with the
// outcome denied that names the principal, through cfg.Audit, and returns an
// error that wraps the answer. The entry of each batch names the principal as
// its subject.
func PruneLocks(ctx context.Context, cfg PruneConfig) (PruneResult, error) {
	p := Prune()
	res := PruneResult{
		Deleted:    0,
		AgeSeconds: int64(p.Age / time.Second),
		MaxRows:    p.MaxRows,
		Batches:    0,
		StopReason: "",
	}

	switch {
	case cfg.Principal.Subject == "" || cfg.Authorizer == nil || cfg.Audit == nil:
		return res, fmt.Errorf("%w: prune principal, authorizer or audit", ErrMissingDependency)
	case cfg.Locks == nil:
		return res, fmt.Errorf("%w: name locks", ErrMissingDependency)
	case cfg.Clock.Now == nil || cfg.Clock.Pause == nil:
		return res, fmt.Errorf("%w: prune clock", ErrMissingDependency)
	}

	start := cfg.Clock.Now()

	e := audit.Entry{
		At: start.UTC(), Namespace: audit.ServerScope, Subject: cfg.Principal.Subject, IDPSubject: "", TokenID: "",
		Action: ActionNameLocksPruned, Object: NameLocksObject, Version: "", ValuePath: "", ValueCount: nil,
		Changes: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelFrom(ctx), Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: "", PrevHash: "", Hash: "", Sequence: 0,
		FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: "", Reason: ReasonNameLocksPruned,
		Origin: nil,
	}

	// The check comes before the first batch, so a denied run deletes nothing.
	if err := denyPrune(ctx, cfg, e); err != nil {
		res.StopReason = PruneStopDenied

		return res, err
	}

	return runBatches(ctx, cfg, e, start.Add(p.MaxRun), res)
}

// PruneConfig holds the dependencies of PruneLocks. Every field is required.
type PruneConfig struct {
	// Principal is the principal that the run acts as: the principal of the
	// purpose name-lock-prune.
	Principal identity.Principal
	// Authorizer decides the check of the run from stored grants.
	Authorizer Authorizer
	// Audit appends the entry of a refused run.
	Audit Auditor
	// Locks holds the counts that the run prunes.
	Locks authgate.NameLockCounter
	// Clock is the time source of the run.
	Clock PruneClock
}

// runBatches deletes batches of old counts until a stop reason of PruneStop
// holds, and adds each batch to res. base is the audit entry of each batch.
func runBatches(
	ctx context.Context, cfg PruneConfig, base audit.Entry, deadline time.Time, res PruneResult,
) (PruneResult, error) {
	p := Prune()
	e := base

	for {
		// The batch gets ctx, not a context with the time bound: a deadline
		// inside a batch would roll the batch back and fail the run.
		n, err := cfg.Locks.PruneNameLocks(ctx, p.Age, p.MaxRows, p.MaxEnded, e)
		if err != nil {
			res.StopReason = PruneStopError

			return res, fmt.Errorf("prune the name counts: %w", err)
		}

		res.Batches++
		res.Deleted += n

		// A batch that deletes less than its limit left no old count.
		if n < int64(p.MaxRows) {
			res.StopReason = PruneStopShortBatch

			return res, nil
		}

		if err := pauseBetweenBatches(ctx, cfg.Clock, p.BatchPause); err != nil {
			res.StopReason = PruneStopContext
			if errors.Is(err, ErrPrunePauseEnded) {
				res.StopReason = PruneStopPauseEnded
			}

			return res, err
		}

		if !cfg.Clock.Now().Before(deadline) {
			res.StopReason = PruneStopTimeBound

			return res, nil
		}
	}
}

// denyPrune asks authz whether caller may prune the name counts. It returns
// nil for an allowed run. For a denial, or for an answer that authz cannot
// give, it appends the entry of the refusal with the outcome denied and the
// cause, and returns an error that wraps the error of authz. A refused append
// joins its error: the run still stops.
func denyPrune(ctx context.Context, cfg PruneConfig, base audit.Entry) error {
	err := cfg.Authorizer.Authorize(ctx, cfg.Principal, identity.ActionServerPruneNameLocks, identity.ServerObject())
	if err == nil {
		return nil
	}

	cause := "the principal may not prune the name counts"
	if !errors.Is(err, identity.ErrDenied) {
		cause = "the authorizer cannot decide"
	}

	e := base
	e.Outcome = audit.OutcomeDenied
	e.Reason = ""
	e.Changes = []audit.Change{
		{Key: "action", Old: nil, New: string(identity.ActionServerPruneNameLocks), Layer: "", TakesEffect: ""},
		{Key: pruneCauseKey, Old: nil, New: cause, Layer: "", TakesEffect: ""},
	}

	// An answer that the authorizer cannot give is a denial (fail closed): the
	// refusal wraps identity.ErrDenied and the answer.
	refusal := fmt.Errorf("prune the name counts: %w", err)
	if !errors.Is(err, identity.ErrDenied) {
		refusal = fmt.Errorf("prune the name counts: %w: %w", identity.ErrDenied, err)
	}

	if _, appendErr := cfg.Audit.AppendServer(ctx, e); appendErr != nil {
		return errors.Join(refusal, fmt.Errorf("append the audit entry of a refused prune: %w", appendErr))
	}

	return refusal
}

// pauseBetweenBatches waits the pause of the clock between two batches. It
// returns an error that wraps the error of ctx when ctx ended. It returns an
// error that wraps ErrPrunePauseEnded when the pause ended early and ctx is
// live.
func pauseBetweenBatches(ctx context.Context, clock PruneClock, d time.Duration) error {
	paused := clock.Pause(ctx, d)

	// Defense in depth: a pause that ends early reports the end of ctx too.
	// This check stays so that a clock whose pause ignores ctx cannot keep
	// the run going after ctx ended.
	ctxErr := ctx.Err()
	if ctxErr == nil && paused {
		return nil
	}

	if ctxErr == nil {
		return fmt.Errorf("prune the name counts: stopped between batches: %w", ErrPrunePauseEnded)
	}

	return fmt.Errorf("prune the name counts: stopped between batches: %w", ctxErr)
}
