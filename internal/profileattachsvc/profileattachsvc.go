// Package profileattachsvc attaches profiles to namespaces, collections and
// units. The jobs of each unit that an attachment covers read the profile with
// the grants of the attachment authority, so an attach needs each action that
// such a job uses.
package profileattachsvc

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("the profile attachment service has a missing dependency")

// ErrNoPrincipal reports a caller that has no principal record, for example a
// bootstrap administrator token. Such a caller has no stable ID, so it cannot
// be an attachment authority. It wraps profile.ErrAttachmentAuthority.
var ErrNoPrincipal = fmt.Errorf(
	"this credential has no active principal: attach the profile as a user or a service account: %w",
	profile.ErrAttachmentAuthority,
)

// ErrGone reports an attachment that does not exist. It wraps
// profile.ErrNotFound. A profile or a tag that does not exist is not ErrGone.
var ErrGone = fmt.Errorf("the profile attachment does not exist: %w", profile.ErrNotFound)

// Profiles finds the live profiles. profile.Store satisfies it.
type Profiles interface {
	// Get returns the live profile ref of ns, or profile.ErrNotFound.
	Get(ctx context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error)
}

// Reads finds the profiles that a revision reads. *profile.Service satisfies
// it.
type Reads interface {
	// ReadClosure returns each profile that the revision at of the profile
	// id reads, also through other profiles. It calls check for each one
	// before it reads its content, and answers the error of check.
	ReadClosure(
		ctx context.Context, ns namespace.Name, id profile.ID, at profile.At,
		check func(context.Context, profile.Profile) error,
	) ([]profile.Profile, error)
}

// Objects finds the live object with a stable ID.
type Objects interface {
	// ObjectByID returns the live unit or collection of ns with the stable ID
	// id, with that ID set, or profile.ErrUnknownObject.
	ObjectByID(ctx context.Context, ns namespace.Name, kind profile.AttachmentKind, id string) (identity.Object, error)
}

// Principals gives the stable ID of a principal.
type Principals interface {
	// IDOf returns the stable ID of the active principal with the subject, or
	// "" when there is none.
	IDOf(ctx context.Context, subject string) (string, error)
}

// Config holds the dependencies of a Service. Each field except Now is
// required.
type Config struct {
	Attachments profile.Attachments
	Profiles    Profiles
	Reads       Reads
	Objects     Objects
	Principals  Principals
	Namespaces  namespace.Store
	Audit       audit.Store
	Authorizer  identity.Authorizer
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// Service attaches and detaches profiles. Each method checks the actions of
// the caller itself, so a caller that skips the checks of its route gets no
// more access.
type Service struct {
	cfg Config
}

// New returns a Service, or ErrMissingDependency.
func New(cfg Config) (*Service, error) {
	if cfg.Attachments == nil || cfg.Profiles == nil || cfg.Reads == nil || cfg.Objects == nil ||
		cfg.Principals == nil || cfg.Namespaces == nil || cfg.Audit == nil || cfg.Authorizer == nil {
		return nil, ErrMissingDependency
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	return &Service{cfg: cfg}, nil
}

// Request is the content of an attach. The profile and the object are not
// checked yet: they come from the caller.
type Request struct {
	Namespace namespace.Name
	Profile   profile.Ref
	Kind      profile.AttachmentKind
	// ObjectID is the stable ID of the unit or the collection. It is empty for
	// a namespace.
	ObjectID string
	// Tag names the revision that a job reads. Empty means latest.
	Tag      profile.TagName
	Position int
	// Reason goes into the audit entry.
	Reason string
}

// Filter selects a page of attachments.
type Filter struct {
	Namespace namespace.Name
	// Profile limits the page to one profile. Nil means each profile.
	Profile *profile.Ref
	// Unit limits the page to the attachments that the unit with this stable
	// ID holds. Empty means each object.
	Unit  string
	After profile.AttachmentID
	Limit int
}

// Attach attaches a profile. The caller becomes the attachment authority. It
// needs profile:attach and profile:open on the profile, profile:open on each
// profile that the tagged revision reads, and unit:manage on the object.
//
// It returns the errors of profile.Attachments.Attach and of ReadClosure,
// identity.ErrDenied, and ErrNoPrincipal.
func (s *Service) Attach(ctx context.Context, a *profile.Actor, in Request) (profile.Attachment, error) {
	if err := audit.ValidateReason(in.Reason); err != nil {
		return profile.Attachment{}, fmt.Errorf("%w: %w", profile.ErrInvalid, err)
	}

	got, err := s.findAttach(ctx, s.recorded(a), in)
	if err != nil {
		return profile.Attachment{}, err
	}

	authority, err := s.authority(ctx, a, in.Namespace, got.profile.ID)
	if err != nil {
		return profile.Attachment{}, err
	}

	att, err := profile.NewAttachment(profile.AttachmentParams{
		ID: profile.NewAttachmentID(), Profile: got.profile.ID, Object: got.object, Tag: in.Tag,
		Position: in.Position, Authority: authority, CreatedBy: a.Principal.Subject, CreatedAt: s.cfg.Now(), Version: 1,
	})
	if err != nil {
		return profile.Attachment{}, fmt.Errorf("attach profile: %w", err)
	}

	fence, err := s.fence(ctx, in.Namespace)
	if err != nil {
		return profile.Attachment{}, err
	}

	e := s.entry(a, att, in.Reason)
	e.Changes = append(e.Changes, change("authority", nil, authority))

	if err = s.cfg.Attachments.Attach(ctx, att, fence, []audit.Entry{e}); err != nil {
		return profile.Attachment{}, fmt.Errorf("attach profile %s: %w", got.profile.Name, err)
	}

	return att, nil
}

// Reauthorize makes the caller the authority of the attachment at. The caller
// needs each action of an attach now.
func (s *Service) Reauthorize(
	ctx context.Context, a *profile.Actor, at profile.AttachmentAnchor, reason string,
) (profile.Attachment, error) {
	if err := audit.ValidateReason(reason); err != nil {
		return profile.Attachment{}, fmt.Errorf("%w: %w", profile.ErrInvalid, err)
	}

	att, err := s.findReauthorize(ctx, s.recorded(a), at.Namespace, at.ID)
	if err != nil {
		return profile.Attachment{}, err
	}

	if att.Version() != at.Version {
		return profile.Attachment{}, staleError(at)
	}

	authority, err := s.authority(ctx, a, at.Namespace, att.Profile())
	if err != nil {
		return profile.Attachment{}, err
	}

	fence, err := s.fence(ctx, at.Namespace)
	if err != nil {
		return profile.Attachment{}, err
	}

	before := att.Authority()
	e := s.entry(a, att, reason)
	e.Changes = append(e.Changes, change("authority", &before, authority))

	out, err := s.cfg.Attachments.Reauthorize(ctx, at, authority, fence, []audit.Entry{e})
	if err != nil {
		return profile.Attachment{}, fmt.Errorf("re-authorize attachment %s: %w", at.ID, err)
	}

	return out, nil
}

// Detach removes the attachment at. It needs profile:attach on the profile and
// unit:manage on the object. For a damaged row it needs both on the namespace. A
// job that already started keeps the profile.
func (s *Service) Detach(ctx context.Context, a *profile.Actor, at profile.AttachmentAnchor, reason string) error {
	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: %w", profile.ErrInvalid, err)
	}

	att, err := s.findDetach(ctx, s.recorded(a), at.Namespace, at.ID)
	if err != nil {
		return err
	}

	fence, err := s.fence(ctx, at.Namespace)
	if err != nil {
		return err
	}

	var e audit.Entry

	switch {
	case att == (profile.Attachment{}):
		e = s.damagedEntry(a, at, reason)
	case att.Version() != at.Version:
		return staleError(at)
	default:
		before := att.Authority()
		e = s.entry(a, att, reason)
		e.Changes = append(e.Changes, change("authority", &before, ""))
	}

	if err = s.cfg.Attachments.Detach(ctx, at, fence, []audit.Entry{e}); err != nil {
		return fmt.Errorf("detach %s: %w", at.ID, err)
	}

	return nil
}

// Get reads one attachment. It needs profile:read on the profile.
func (s *Service) Get(
	ctx context.Context, a *profile.Actor, ns namespace.Name, id profile.AttachmentID,
) (profile.Attachment, error) {
	return s.findRead(ctx, s.recorded(a), ns, id)
}

// List reads one page, ordered by ID. It needs profile:read on the namespace.
func (s *Service) List(ctx context.Context, a *profile.Actor, f Filter) ([]profile.Attachment, error) {
	check := s.recorded(a)
	if err := check(ctx, identity.ActionProfileRead, identity.NamespaceObject(f.Namespace)); err != nil {
		return nil, err
	}

	q := profile.AttachmentFilter{
		Namespace: f.Namespace, Profile: "", Object: identity.Object{}, After: f.After, Limit: f.Limit,
	}

	if f.Profile != nil {
		p, err := s.cfg.Profiles.Get(ctx, f.Namespace, *f.Profile)
		if err != nil {
			return nil, fmt.Errorf("get profile %s: %w", *f.Profile, err)
		}

		q.Profile = p.ID
	}

	if f.Unit != "" {
		obj, err := s.object(ctx, f.Namespace, profile.AttachmentUnit, f.Unit)
		if err != nil {
			return nil, err
		}

		q.Object = obj
	}

	page, err := s.cfg.Attachments.ListAttachments(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list the attachments of %s: %w", f.Namespace, err)
	}

	return page, nil
}

// staleError refuses a write of another version than the caller read. The store
// compares the version too. This check stays, because the audit entry names the
// authority of the version that the service read.
func staleError(at profile.AttachmentAnchor) error {
	return fmt.Errorf("%w: attachment %s is not at version %d", profile.ErrConflict, at.ID, at.Version)
}

// authority returns the stable ID of the caller, who becomes the authority of an
// attachment of the profile id. A caller that cannot be one is refused, with an
// audit entry.
func (s *Service) authority(ctx context.Context, a *profile.Actor, ns namespace.Name, id profile.ID) (string, error) {
	got, err := s.principalID(ctx, a)
	if !errors.Is(err, ErrNoPrincipal) {
		return got, err
	}

	obj, objErr := profile.ObjectOf(ns, id)
	if objErr != nil {
		return "", errors.Join(err, objErr)
	}

	return "", s.recordRefusal(ctx, a, identity.ActionProfileAttach, obj, err)
}

func (s *Service) principalID(ctx context.Context, a *profile.Actor) (string, error) {
	// A job token acts for the job and not for its principal. A job must not
	// give its principal as the authority of the next jobs.
	if a.Principal.Credential == identity.CredentialJobToken || a.Principal.JobID != "" {
		return "", ErrNoPrincipal
	}

	id, err := s.cfg.Principals.IDOf(ctx, a.Principal.Subject)
	if err != nil {
		return "", fmt.Errorf("read the principal of the caller: %w", err)
	}

	if id == "" {
		return "", ErrNoPrincipal
	}

	return id, nil
}

func (s *Service) fence(ctx context.Context, ns namespace.Name) (namespace.Fence, error) {
	n, err := s.cfg.Namespaces.GetNamespace(ctx, ns)
	if err != nil {
		return namespace.Fence{}, fmt.Errorf("read namespace %s: %w", ns, err)
	}

	return n.Fence(), nil
}
