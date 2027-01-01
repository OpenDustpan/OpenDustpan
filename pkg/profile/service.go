package profile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrMissingDependency reports a Config without a required port.
var ErrMissingDependency = errors.New("missing dependency")

// Sealer seals and opens the secrets of a profile under the data key of a
// scope. *secret.Service implements it.
type Sealer interface {
	Encrypt(ctx context.Context, scope secret.Scope, plaintexts [][]byte) ([][]byte, error)
	Decrypt(ctx context.Context, scope secret.Scope, ciphertexts [][]byte) ([][]byte, error)
}

// Config holds the dependencies of a Service.
type Config struct {
	Store      Store
	Namespaces namespace.Store
	Sealer     Sealer
	Audit      audit.Store
	Authorizer identity.Authorizer
	// Sessions persists open sessions. It is required: Open and ReadSession
	// fail without it.
	Sessions Sessions
	// Evaluator computes the expressions of an open. It is required: Open
	// fails without it.
	Evaluator Evaluator
	// Notifier receives the notifications of the changes of tags, labels
	// deletions, restores and retractions. Nil means that the service sends none, and logs each
	// one that it does not send.
	Notifier notify.Outbox
	Now      func() time.Time
	// Retention is the recovery window of a deleted profile: a delete sets
	// the end of the window to the time of the delete plus Retention. Zero
	// means DeletedRetention. A value below zero is refused.
	Retention time.Duration
	// Logger receives the warning of an audit entry that could not be
	// written. Nil means that the warning goes nowhere. A warning holds no
	// value and no error text.
	Logger *slog.Logger
}

// Service implements the profile use cases. Each method checks the actions
// it needs for the caller, on the namespace of the profile. A grant on one
// profile does not exist yet, so a grant on the namespace is the narrowest
// grant that works.
type Service struct {
	store      Store
	namespaces namespace.Store
	sealer     Sealer
	audit      audit.Store
	authz      identity.Authorizer
	sessions   Sessions
	evaluator  Evaluator
	notifier   notify.Outbox
	now        func() time.Time
	retention  time.Duration
	logger     *slog.Logger
	// units is nil when the server cannot find a stack or a workspace.
	units unitResolver
	// freshGuard says if a reveal needs a fresh authentication. Its check
	// returns ErrFreshRequired, so a refusal of the guard means that the
	// reveal needs the check of the caller.
	freshGuard freshstep.Guard
	// onLostRefusal counts the entry of a refusal that was not written. It may be nil.
	onLostRefusal func()
	attachments   Attachments
	authority     authorityReader
}

// options holds the values that the options of NewService set.
type options struct {
	freshPolicy   freshstep.Policy
	units         unitResolver
	onLostRefusal func()
	attachments   Attachments
	authority     authorityReader
}

// Option changes a Service that NewService makes.
type Option func(*options)

// WithFreshPolicy sets the policy that says if a reveal needs a fresh
// authentication. With no policy, or a nil policy, a reveal needs one.
func WithFreshPolicy(p freshstep.Policy) Option {
	return func(o *options) { o.freshPolicy = p }
}

// WithLostRefusalCount sets the function that runs once for each refusal whose audit
// entry was not written. The server counts them, so that an operator gets an alert.
// With no function, or a nil one, only the log has the lost entry.
func WithLostRefusalCount(count func()) Option {
	return func(o *options) { o.onLostRefusal = count }
}

// optionsOf runs opts and returns the values that they set.
func optionsOf(opts []Option) options {
	o := options{freshPolicy: nil, units: nil, attachments: nil, authority: nil, onLostRefusal: nil}

	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}

	return o
}

// refuseFresh is the check of the fresh step guard. The check of the caller
// needs the options of the read, so the guard only says that a step is needed.
func refuseFresh(context.Context, string) error {
	return ErrFreshRequired
}

// newFreshGuard returns the fresh step guard of policy. A nil policy requires
// a step (fail closed).
func newFreshGuard(policy freshstep.Policy) (freshstep.Guard, error) {
	if policy == nil {
		policy = freshstep.PolicyFunc(nil)
	}

	guard, err := freshstep.NewGuard(policy, refuseFresh)
	if err != nil {
		return freshstep.Guard{}, fmt.Errorf("%w: fresh step guard: %w", ErrMissingDependency, err)
	}

	return guard, nil
}

// Actor is the caller of a use case. By is the template of the audit entry:
// the caller fills who and where, and the service fills the action, the
// object and the time.
type Actor struct {
	Principal identity.Principal
	By        audit.Entry
}

// Target names one profile.
type Target struct {
	Namespace namespace.Name
	Ref       Ref
}

// NewProfile is the content of a create.
type NewProfile struct {
	Name     Name
	Document []byte
	Reason   string
}

// Change is the content of a save. Base is the number of the revision that
// the caller read.
type Change struct {
	Base     int
	Document []byte
	Reason   string
}

// RevisionPage selects revisions: those with a number below Before (0 means
// from the newest), at most Limit.
type RevisionPage struct {
	Before int
	Limit  int
}

// ReadOptions selects what a read answers. Revision 0 and no Tag is the
// newest. Reveal
// also answers the plain text of each secret: it needs profile:open and a
// fresh authentication, and writes an audit entry of the kind reveal before
// it answers. If the entry fails, no value leaves.
//
// Fresh checks the fresh authentication of the caller, and returns the error
// that refuses the reveal. A reveal with no Fresh fails with ErrFreshRequired.
// A refused reveal writes an entry of the kind reveal with the outcome
// failure.
//
// Tag names the revision by a tag in place of Revision. At most one of them
// is set.
type ReadOptions struct {
	Fresh    func() error
	Revision int
	Tag      TagName
	Reveal   bool
}

// View is a revision read for a caller. Entries never hold a secret value.
// Secrets holds the plain text of each secret, by path, and only when the
// read revealed them.
type View struct {
	Profile  Profile
	Revision Revision
	Entries  []Entry
	Blocks   []Entry
	Secrets  map[string]string
}

// NewService returns a Service. It returns ErrMissingDependency when a port
// is missing. A nil Now uses time.Now.
func NewService(cfg Config, opts ...Option) (*Service, error) {
	if cfg.Store == nil || cfg.Namespaces == nil || cfg.Sealer == nil || cfg.Audit == nil || cfg.Authorizer == nil ||
		cfg.Sessions == nil || cfg.Evaluator == nil {
		return nil, fmt.Errorf(
			"%w: store, namespaces, sealer, audit, authorizer, sessions and evaluator",
			ErrMissingDependency,
		)
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	retention, err := retentionOf(cfg.Retention)
	if err != nil {
		return nil, err
	}

	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	o := optionsOf(opts)

	guard, err := newFreshGuard(o.freshPolicy)
	if err != nil {
		return nil, err
	}

	s := &Service{
		store:      cfg.Store,
		namespaces: cfg.Namespaces,
		sealer:     cfg.Sealer,
		audit:      cfg.Audit,
		authz:      cfg.Authorizer,
		sessions:   cfg.Sessions,
		evaluator:  cfg.Evaluator,
		notifier:   cfg.Notifier,
		now:        now,
		retention:  retention,
		logger:     logger,
		units:      o.units, attachments: o.attachments, authority: o.authority,
		freshGuard: guard,

		onLostRefusal: o.onLostRefusal,
	}

	return s, nil
}

// retentionOf returns the recovery window that the setting d gives: zero
// means DeletedRetention, and a value below zero is refused with ErrInvalid.
func retentionOf(d time.Duration) (time.Duration, error) {
	switch {
	case d < 0:
		return 0, fmt.Errorf("%w: a retention below zero", ErrInvalid)
	case d == 0:
		return DeletedRetention, nil
	default:
		return d, nil
	}
}

// Create makes the profile with revision 1. A document with a routing
// change also needs profile:open, and a refusal for it writes an audit entry
// with the outcome denied.
func (s *Service) Create(ctx context.Context, a *Actor, ns namespace.Name, in NewProfile) (Profile, Revision, error) {
	if err := s.require(ctx, a, ns, identity.ActionProfileWrite); err != nil {
		return Profile{}, Revision{}, err
	}

	if _, err := ParseName(string(in.Name)); err != nil {
		return Profile{}, Revision{}, err
	}

	if err := audit.ValidateReason(in.Reason); err != nil {
		return Profile{}, Revision{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	doc, named, err := parseForSave(ns, in.Document)
	if err != nil {
		return Profile{}, Revision{}, s.refuseDocument(ctx, a, ns, profileRef{id: "", name: in.Name}, err)
	}

	id := NewID()

	reads, err := s.resolveReads(ctx, a, readsJob{ns: ns, id: id, name: in.Name, doc: doc, before: nil, rev: 0})
	if err != nil {
		return Profile{}, Revision{}, err
	}

	units, err := s.resolveUnits(ctx, a, unitsJob{ns: ns, id: id, name: in.Name, rev: 0}, named)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	fence, err := s.fence(ctx, ns)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	at := s.now().UTC()
	p := Profile{
		ID: id, Namespace: ns, Name: in.Name, Latest: 1, CreatedAt: at, CreatedBy: a.Principal.Subject, UpdatedAt: at,
		DeletionProtection: false,
	}

	stored, flags, err := s.seal(ctx, a, sealJob{p: p, before: nil, doc: doc, rollback: false, rev: 0})
	if err != nil {
		return Profile{}, Revision{}, err
	}

	r := newRevision(id, 1, stored, at)
	r.Author, r.Reason, r.Reads, r.Units = a.Principal.Subject, in.Reason, reads, units
	e := s.entry(a, record{
		ns: ns, action: identity.ActionProfileWrite, id: id, name: in.Name, rev: 1, kind: audit.KindChange,
		reason: in.Reason,
	})

	created, err := s.store.Create(ctx, p, r, fence, append([]audit.Entry{e}, flagEntries(&e, flags)...))
	if err != nil {
		return Profile{}, Revision{}, fmt.Errorf("create profile %s: %w", in.Name, s.refuseRace(ctx, a, p, 0, err))
	}

	return created, r, nil
}

// Locate finds the profile that a write or a delete acts on. It checks action
// on the profile, which is the action of the route, and not profile:read:
// a caller that may only write can still save. The action must be
// profile:write or profile:manage.
func (s *Service) Locate(ctx context.Context, a *Actor, t Target, action identity.Action) (Profile, error) {
	if action != identity.ActionProfileWrite && action != identity.ActionProfileManage {
		return Profile{}, fmt.Errorf("%w: locate needs profile:write or profile:manage", ErrInvalid)
	}

	return s.findAuthorized(ctx, a, t, action)
}

// Get reads the metadata of one profile.
func (s *Service) Get(ctx context.Context, a *Actor, t Target) (Profile, error) {
	return s.findAuthorized(ctx, a, t, identity.ActionProfileRead)
}

// List reads one page of profiles of the namespace in q. It leaves out each profile whose
// read an access limit refuses the caller.
func (s *Service) List(ctx context.Context, a *Actor, q Filter) (Page, error) {
	if err := s.require(ctx, a, q.Namespace, identity.ActionProfileRead); err != nil {
		return Page{}, err
	}

	if gate.LimitsExist(ctx, s.authz) {
		page, err := s.unlimitedPage(ctx, a, q)
		if err != nil {
			return Page{}, fmt.Errorf("list profiles: %w", err)
		}

		return page, nil
	}

	page, err := s.store.List(ctx, q)
	if err != nil {
		return Page{}, fmt.Errorf("list profiles: %w", err)
	}

	return page, nil
}

// Revisions reads the revisions of a profile, newest first.
func (s *Service) Revisions(ctx context.Context, a *Actor, t Target, page RevisionPage) ([]Revision, error) {
	p, err := s.Get(ctx, a, t)
	if err != nil {
		return nil, err
	}

	revs, err := s.store.Revisions(ctx, t.Namespace, p.ID, page.Before, page.Limit)
	if err != nil {
		return nil, fmt.Errorf("list revisions of %s: %w", p.Name, err)
	}

	return revs, nil
}

// Read reads one revision of a profile.
func (s *Service) Read(ctx context.Context, a *Actor, t Target, o ReadOptions) (View, error) {
	p, err := s.findAuthorized(ctx, a, t, identity.ActionProfileRead)
	if err != nil {
		return View{}, err
	}

	if o.Reveal {
		if revealErr := s.authorizeReveal(ctx, a, p, o); revealErr != nil {
			return View{}, revealErr
		}
	}

	at := At{Number: o.Revision, Tag: o.Tag}

	r, err := s.store.Revision(ctx, t.Namespace, p.ID, at)
	if err != nil {
		return View{}, fmt.Errorf("read %s of %s: %w", describeAt(at), p.Name, err)
	}

	doc, err := ParseDocument(r.Document)
	if err != nil {
		return View{}, fmt.Errorf("stored revision %d of %s: %w", r.Number, p.Name, err)
	}

	v := View{Profile: p, Revision: r, Entries: doc.Entries(), Blocks: doc.LoginBlocks(), Secrets: nil}

	computed := doc.computedAccess(s.evaluator.Reads)
	for i := range v.Entries {
		if access, ok := computed[v.Entries[i].Path]; ok {
			v.Entries[i].Access = access
		}
	}

	if !o.Reveal {
		return v, nil
	}

	// Nobody opens a retracted revision, so nobody reveals its secrets. The
	// refusal writes an audit entry with the outcome failure.
	if r.Retracted != nil {
		return View{}, s.refuseReveal(ctx, a, p, audit.OutcomeFailure, fmt.Errorf(
			"%w: revision %d of %s is retracted: its secrets are not shown", ErrInvalid, r.Number, p.Name,
		))
	}

	return s.reveal(ctx, a, v, doc)
}

// parseForSave parses the text of a create or a save of a profile of ns, and
// checks the rules that hold for a new text only. A stored text can break them, and
// a read or an open of it must still work. It returns the sources that the text
// names, with no stable ID.
func parseForSave(ns namespace.Name, text []byte) (*Document, []UnitRead, error) {
	doc, err := ParseDocument(text)
	if err != nil {
		return nil, nil, err
	}

	named, err := doc.checkNewText(ns)
	if err != nil {
		return nil, nil, err
	}

	return doc, named, nil
}

// checkNewText checks the rules for each text that becomes a new revision of a
// profile of ns: a create, a save and a rollback. It returns the sources that
// the text names, with no stable ID.
func (d *Document) checkNewText(ns namespace.Name) ([]UnitRead, error) {
	named, err := d.unitSources(ns)
	if err != nil {
		return nil, err
	}

	if err := d.refuseBlockNeverStore(); err != nil {
		return nil, err
	}

	return named, nil
}

// Save adds a revision on top of the revision that the caller read. A routing
// change also needs profile:open, and a refusal for it writes an audit entry
// with the outcome denied.
func (s *Service) Save(ctx context.Context, a *Actor, t Target, in Change) (Profile, Revision, error) {
	p, prev, err := s.prepare(ctx, a, t, in.Base, in.Reason)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	doc, named, err := parseForSave(p.Namespace, in.Document)
	if err != nil {
		return Profile{}, Revision{}, s.refuseDocument(ctx, a, p.Namespace, profileRef{id: p.ID, name: p.Name}, err)
	}

	reads, err := s.resolveReads(
		ctx,
		a,
		readsJob{ns: p.Namespace, id: p.ID, name: p.Name, doc: doc, before: prev.reads, rev: p.Latest},
	)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	units, err := s.resolveUnits(ctx, a, unitsJob{ns: p.Namespace, id: p.ID, name: p.Name, rev: p.Latest}, named)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	return s.commit(
		ctx,
		a,
		p,
		pending{
			prev: prev.doc, doc: doc, reason: in.Reason, reads: reads, units: units, changes: nil, rollback: false,
			rev: p.Latest,
		},
	)
}

// record is what the audit entry of one write names.
type record struct {
	ns     namespace.Name
	action identity.Action
	id     ID
	name   Name
	rev    int
	kind   audit.Kind
	reason string
}

// pending is a document that a save adds on top of prev.
type pending struct {
	prev   *Document
	doc    *Document
	reason string
	// reads are the reads of doc, which resolveReads checked.
	reads []ID
	// units are the sources of the blocks of doc.
	units []UnitRead
	// changes are more changes for the audit entry of the save, for
	// example the revision of a rollback.
	changes []audit.Change
	// rollback reports that doc is an earlier revision of the profile, so its
	// IDs are IDs of the profile.
	rollback bool
	// rev is the stored revision that the audit entry of a refusal names: that earlier
	// revision, or the one that a save replaces.
	rev int
}

// base is a stored revision that a write builds on or goes back to: its
// document, its reads and its sources.
type base struct {
	doc   *Document
	reads []ID
	units []UnitRead
}

// sealJob is one document that the service seals for a profile. before is
// the revision that the document replaces, or nil.
type sealJob struct {
	p      Profile
	before *Document
	doc    *Document
	// rollback reports that doc is an earlier revision of the profile.
	rollback bool
	// rev is the stored revision that the audit entry of a refusal names, or 0.
	rev int
}

func (s *Service) require(ctx context.Context, a *Actor, ns namespace.Name, action identity.Action) error {
	if err := s.authz.Authorize(ctx, a.Principal, action, identity.NamespaceObject(ns)); err != nil {
		return fmt.Errorf("authorize %s: %w", action, err)
	}

	return nil
}

func (s *Service) fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	n, err := s.namespaces.GetNamespace(ctx, ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	return n.Fence(), nil
}

// entry makes the audit entry of one write. It names the profile and never a
// value.
func (s *Service) entry(a *Actor, r record) audit.Entry {
	e := a.By
	e.At = s.now().UTC()
	e.Namespace = r.ns
	e.Subject = a.Principal.Subject
	e.TokenID = a.Principal.TokenID
	e.Action = string(r.action)
	e.Object = identity.NamespaceObject(r.ns).String()
	e.ObjectID = string(r.id)
	e.Kind = r.kind
	e.Outcome = audit.OutcomeSuccess
	e.Reason = r.reason
	e.Changes = []audit.Change{{Key: "profile", Old: nil, New: string(r.name), Layer: "", TakesEffect: ""}}

	if r.rev > 0 {
		e.Version = itoa(r.rev)
	}

	return e
}

// sealedDocument is a document that sealDocument sealed: the text to store, its parsed
// form and what arrived with no ID.
type sealedDocument struct {
	text    []byte
	doc     *Document
	arrived arrival
}

// seal seals the document of job, checks the right to make the change against the
// revision that the document replaces, and returns the text to store and the flags
// that the document sets or clears. The refusal of a stored text writes an audit entry
// and names nothing for a caller with no profile:read.
func (s *Service) seal(ctx context.Context, a *Actor, job sealJob) ([]byte, []flagChange, error) {
	sealed, err := s.sealDocument(ctx, job)
	if err != nil {
		if job.rollback {
			err = s.refuseStored(ctx, a, job.p, job.rev, err)
		} else {
			err = s.refuseDocument(ctx, a, job.p.Namespace, profileRef{id: job.p.ID, name: job.p.Name}, err)
		}

		return nil, nil, err
	}

	flags, err := s.authorizeChange(ctx, a, documentChange{
		p: job.p, before: job.before, after: sealed.doc, arrived: sealed.arrived, stored: job.rollback, rev: job.rev,
	})
	if err != nil {
		return nil, nil, err
	}

	return sealed.text, flags, nil
}

// sealDocument checks the IDs of the document of job against the revision that it
// replaces, checks each $sealed value, gives an ID to each entry and login block that
// has none, and seals each $secret.
func (s *Service) sealDocument(ctx context.Context, job sealJob) (sealedDocument, error) {
	var none sealedDocument

	sc, err := scopeOf(job.p.Namespace, job.p.ID)
	if err != nil {
		return none, err
	}

	if !job.rollback {
		if idErr := job.doc.checkKnownIDs(job.before); idErr != nil {
			return none, idErr
		}
	}

	if sealErr := s.checkSealed(ctx, sc, job.doc); sealErr != nil {
		return none, sealErr
	}

	arrived := job.doc.assignIDs()
	if job.rollback {
		// The caller sent no text, so no entry can keep its $id line.
		arrived.noID = nil
	}

	text, err := job.doc.Seal(func(plain [][]byte) ([][]byte, error) {
		out, encErr := s.sealer.Encrypt(ctx, sc, plain)
		if encErr != nil {
			return nil, fmt.Errorf("seal secrets: %w", encErr)
		}

		return out, nil
	})
	if err != nil {
		return none, err
	}

	// The seal writes the text again, so a block can now be above its limit.
	after, err := ParseDocument(text)
	if err != nil {
		return none, err
	}

	return sealedDocument{text: text, doc: after, arrived: arrived}, nil
}

// checkSealed opens each $sealed value of doc under the scope sc, so a value
// that was copied from another profile fails.
func (s *Service) checkSealed(ctx context.Context, sc secret.Scope, doc *Document) error {
	secrets, err := doc.Secrets()
	if err != nil {
		return err
	}

	var sealed [][]byte

	for _, sec := range secrets {
		if sec.Sealed != nil {
			sealed = append(sealed, sec.Sealed)
		}
	}

	if len(sealed) == 0 {
		return nil
	}

	if _, err = s.sealer.Decrypt(ctx, sc, sealed); err != nil {
		// A server with no key, or with another key, cannot open a good value either. That
		// is a fault of the server, and not of the document. On a server that has
		// its key, a hostile text cannot cause it: the ID of the key comes only from the key
		// row that the server stored for the profile, and a $sealed value holds no ID. On a
		// server with no key, each $sealed value gives it.
		fault := errors.Is(err, secret.ErrKeyNotConfigured) || errors.Is(err, secret.ErrWrapperMismatch)
		if errors.Is(err, secret.ErrDecrypt) && !fault {
			return fmt.Errorf("%w: a $sealed value does not belong to this profile: send $secret to set a value",
				ErrInvalid)
		}

		return fmt.Errorf("check sealed values: %w", err)
	}

	return nil
}

// authorizeReveal checks that the caller may reveal: it needs profile:open,
// and then a fresh authentication. A refusal of profile:open writes the denied
// entry, and a refusal of the fresh authentication writes the failure entry.
func (s *Service) authorizeReveal(ctx context.Context, a *Actor, p Profile, o ReadOptions) error {
	if err := s.requireOpen(ctx, a, p.Namespace, p.ID); err != nil {
		if errors.Is(err, identity.ErrDenied) {
			return s.refuseReveal(ctx, a, p, audit.OutcomeDenied, err)
		}

		return err
	}

	// Defense in depth: the adapter checks the session too, and the
	// authorizer does not know the time of the sign-in.
	return s.requireFresh(ctx, a, p, o)
}

// requireFresh runs the check of a fresh authentication of a reveal. A refusal
// writes the audit entry of a failed reveal, and fails closed with the error
// of the check. It asks for no step, and writes no entry, when the fresh step
// guard does not require a step.
//
// Defense in depth: the handler asks the same policy too. This check stays so
// that a new caller of the service cannot skip it, and it does not rely on the
// handler or on the store.
func (s *Service) requireFresh(ctx context.Context, a *Actor, p Profile, o ReadOptions) error {
	if s.freshGuard.Require(ctx, a.By.Subject) == nil {
		return nil
	}

	err := ErrFreshRequired
	if o.Fresh != nil {
		if err = o.Fresh(); err == nil {
			return nil
		}
	}

	return s.refuseReveal(ctx, a, p, audit.OutcomeFailure, err)
}

// refuseReveal writes the audit entry of a reveal of p that profile:open, the
// fresh authentication or a retraction refused with err, and answers the error for
// the caller.
func (s *Service) refuseReveal(ctx context.Context, a *Actor, p Profile, outcome audit.Outcome, err error) error {
	e := s.entry(a, record{
		ns: p.Namespace, action: identity.ActionProfileOpen, id: p.ID, name: p.Name, rev: 0,
		kind: audit.KindReveal, reason: "",
	})
	e.Outcome = outcome

	return s.refused(ctx, e, err)
}

// reveal opens the secrets of v, writes the audit entry and answers them.
func (s *Service) reveal(ctx context.Context, a *Actor, v View, doc *Document) (View, error) {
	secrets, err := doc.Secrets()
	if err != nil {
		return View{}, err
	}

	plain, err := s.openSecrets(ctx, v, secrets)
	if err != nil {
		return View{}, err
	}

	fence, err := s.fence(ctx, v.Profile.Namespace)
	if err != nil {
		return View{}, err
	}

	count := int64(len(secrets))
	e := s.entry(a, record{
		ns: v.Profile.Namespace, action: identity.ActionProfileOpen, id: v.Profile.ID, name: v.Profile.Name,
		rev: v.Revision.Number, kind: audit.KindReveal, reason: "",
	})
	e.ValueCount = &count

	if _, err = s.audit.Append(ctx, fence, e); err != nil {
		return View{}, fmt.Errorf("record reveal of %s: %w", v.Profile.Name, err)
	}

	v.Secrets = make(map[string]string, len(secrets))
	for i, sec := range secrets {
		v.Secrets[sec.Path] = string(plain[i])
	}

	return v, nil
}

func (s *Service) openSecrets(ctx context.Context, v View, picked []Secret) ([][]byte, error) {
	if len(picked) == 0 {
		return [][]byte{}, nil
	}

	sealed := make([][]byte, len(picked))
	for i, sec := range picked {
		sealed[i] = sec.Sealed
	}

	sc, err := scopeOf(v.Profile.Namespace, v.Profile.ID)
	if err != nil {
		return nil, err
	}

	plain, err := s.sealer.Decrypt(ctx, sc, sealed)
	if err != nil {
		return nil, fmt.Errorf("open secrets of %s: %w", v.Profile.Name, err)
	}

	return plain, nil
}

// prepare checks the caller and the base of a save, and parses the revision
// that the save builds on.
func (s *Service) prepare(
	ctx context.Context,
	a *Actor,
	t Target,
	number int,
	reason string,
) (Profile, base, error) {
	p, err := s.findAuthorized(ctx, a, t, identity.ActionProfileWrite)
	if err != nil {
		return Profile{}, base{}, err
	}

	if number < 1 {
		return Profile{}, base{}, fmt.Errorf("%w: name the revision that you read: send If-Match", ErrInvalid)
	}

	if err = audit.ValidateReason(reason); err != nil {
		return Profile{}, base{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	if p.Latest != number {
		return Profile{}, base{}, fmt.Errorf("%w: revision %d is not the newest revision of %s (%d): read it again",
			ErrConflict, number, p.Name, p.Latest)
	}

	r, err := s.store.Revision(ctx, t.Namespace, p.ID, At{Number: number, Tag: ""})
	if err != nil {
		return Profile{}, base{}, fmt.Errorf("read revision %d of %s: %w", number, p.Name, err)
	}

	prev, err := s.storedDocument(ctx, a, p, r)
	if err != nil {
		return Profile{}, base{}, err
	}

	return p, base{doc: prev, reads: r.Reads, units: r.Units}, nil
}

// commit seals the document of ch and adds it as the next revision of p.
func (s *Service) commit(ctx context.Context, a *Actor, p Profile, ch pending) (Profile, Revision, error) {
	fence, err := s.fence(ctx, p.Namespace)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	stored, flags, err := s.seal(
		ctx,
		a,
		sealJob{p: p, before: ch.prev, doc: ch.doc, rollback: ch.rollback, rev: ch.rev},
	)
	if err != nil {
		return Profile{}, Revision{}, err
	}

	at := s.now().UTC()
	number := p.Latest + 1
	r := newRevision(p.ID, number, stored, at)
	r.Author, r.Reason, r.Reads, r.Units = a.Principal.Subject, ch.reason, ch.reads, ch.units
	e := s.entry(a, record{
		ns: p.Namespace, action: identity.ActionProfileWrite, id: p.ID, name: p.Name, rev: number,
		kind: audit.KindChange, reason: ch.reason,
	})
	e.Changes = append(e.Changes, ch.changes...)

	updated, err := s.store.Save(
		ctx,
		Anchor{Namespace: p.Namespace, ID: p.ID, Latest: p.Latest},
		r,
		fence,
		append([]audit.Entry{e}, flagEntries(&e, flags)...),
	)
	if err != nil {
		return Profile{}, Revision{}, fmt.Errorf("save profile %s: %w", p.Name, s.refuseRace(ctx, a, p, ch.rev, err))
	}

	return updated, r, nil
}

func scopeOf(ns namespace.Name, id ID) (secret.Scope, error) {
	sc, err := secret.NewScope(ns, string(id))
	if err != nil {
		return secret.Scope{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return sc, nil
}

// newRevision makes the revision of a stored text. The caller sets the author
// and the reason.
func newRevision(id ID, number int, text []byte, at time.Time) Revision {
	sum := sha256.Sum256(text)

	return Revision{
		Profile: id, Number: number, Document: text, SHA256: hex.EncodeToString(sum[:]),
		Author: "", CreatedAt: at, Reason: "", Reads: nil, Units: nil, Retracted: nil,
	}
}
