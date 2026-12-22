package profileattachsvc

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// maxObjectIDLength is the longest stable ID of a unit or a collection.
const maxObjectIDLength = 64

// Check decides one action on one object. It returns an error that wraps
// identity.ErrDenied for a refusal, and it records the refusal.
type Check func(ctx context.Context, action identity.Action, obj identity.Object) error

// CheckAttach runs the checks of Attach with check and writes nothing else. A
// route runs it before it answers a replay, so a caller who lost an action
// never gets the stored answer.
func (s *Service) CheckAttach(ctx context.Context, check Check, in Request) error {
	_, err := s.findAttach(ctx, check, in)

	return err
}

// CheckReauthorize runs the checks of Reauthorize with check.
func (s *Service) CheckReauthorize(
	ctx context.Context, check Check, ns namespace.Name, id profile.AttachmentID,
) error {
	_, err := s.findReauthorize(ctx, check, ns, id)

	return err
}

// CheckDetach runs the checks of Detach with check.
func (s *Service) CheckDetach(ctx context.Context, check Check, ns namespace.Name, id profile.AttachmentID) error {
	_, err := s.findDetach(ctx, check, ns, id)

	return err
}

// CheckRead runs the check of Get with check.
func (s *Service) CheckRead(ctx context.Context, check Check, ns namespace.Name, id profile.AttachmentID) error {
	_, err := s.findRead(ctx, check, ns, id)

	return err
}

// checked is what an attach acts on, after its checks.
type checked struct {
	profile profile.Profile
	object  identity.Object
}

// findAttach finds the profile and the object of in and checks each action.
// The checks of the profile come first, and the reads of the profile come
// last: the errors of the reads name other profiles, so only a caller who may
// open the profile sees them.
func (s *Service) findAttach(ctx context.Context, check Check, in Request) (checked, error) {
	p, err := s.cfg.Profiles.Get(ctx, in.Namespace, in.Profile)
	if err != nil {
		return checked{}, s.missing(ctx, check, in.Namespace, fmt.Errorf("get profile %s: %w", in.Profile, err),
			identity.ActionProfileAttach, identity.ActionProfileOpen)
	}

	if denied := onProfile(ctx, check, p, identity.ActionProfileAttach, identity.ActionProfileOpen); denied != nil {
		return checked{}, denied
	}

	obj, err := s.object(ctx, in.Namespace, in.Kind, in.ObjectID)
	if err != nil {
		return checked{}, s.missing(ctx, check, in.Namespace, err, identity.ActionUnitManage)
	}

	if err := check(ctx, identity.ActionUnitManage, obj); err != nil {
		return checked{}, err
	}

	return checked{profile: p, object: obj}, s.checkReads(ctx, check, p, in.Tag)
}

// findReauthorize finds the attachment id and checks each action of an
// attach.
func (s *Service) findReauthorize(
	ctx context.Context, check Check, ns namespace.Name, id profile.AttachmentID,
) (profile.Attachment, error) {
	att, err := s.cfg.Attachments.Attachment(ctx, ns, id)
	if err != nil {
		return profile.Attachment{}, s.missing(ctx, check, ns, attachmentError(id, err),
			identity.ActionProfileAttach, identity.ActionProfileOpen, identity.ActionUnitManage)
	}

	p, err := s.cfg.Profiles.Get(ctx, ns, profile.RefByID(att.Profile()))
	if err != nil {
		return profile.Attachment{}, s.missing(ctx, check, ns, fmt.Errorf("get profile %s: %w", att.Profile(), err),
			identity.ActionProfileAttach, identity.ActionProfileOpen, identity.ActionUnitManage)
	}

	if err := onProfile(ctx, check, p, identity.ActionProfileAttach, identity.ActionProfileOpen); err != nil {
		return profile.Attachment{}, err
	}

	if err := check(ctx, identity.ActionUnitManage, att.Object()); err != nil {
		return profile.Attachment{}, err
	}

	return att, s.checkReads(ctx, check, p, att.Tag())
}

// findDetach finds the attachment id and checks the actions of a detach. It
// needs no profile:open: a detach only takes values away. For a damaged row it
// returns the zero Attachment.
func (s *Service) findDetach(
	ctx context.Context, check Check, ns namespace.Name, id profile.AttachmentID,
) (profile.Attachment, error) {
	att, err := s.cfg.Attachments.Attachment(ctx, ns, id)
	if errors.Is(err, profile.ErrInvalid) {
		return profile.Attachment{}, checkDamaged(ctx, check, ns)
	}

	if err != nil {
		return profile.Attachment{}, s.missing(ctx, check, ns, attachmentError(id, err),
			identity.ActionProfileAttach, identity.ActionUnitManage)
	}

	if err := onProfileID(ctx, check, ns, att.Profile(), identity.ActionProfileAttach); err != nil {
		return profile.Attachment{}, err
	}

	if err := check(ctx, identity.ActionUnitManage, att.Object()); err != nil {
		return profile.Attachment{}, err
	}

	return att, nil
}

// checkDamaged checks the actions of a detach of a row that does not decode. The
// row may name a wrong profile or object, so the caller needs the actions on the
// whole namespace.
func checkDamaged(ctx context.Context, check Check, ns namespace.Name) error {
	for _, action := range []identity.Action{identity.ActionProfileAttach, identity.ActionUnitManage} {
		if err := check(ctx, action, identity.NamespaceObject(ns)); err != nil {
			return err
		}
	}

	return nil
}

// findRead finds the attachment id and checks profile:read on its profile.
func (s *Service) findRead(
	ctx context.Context, check Check, ns namespace.Name, id profile.AttachmentID,
) (profile.Attachment, error) {
	att, err := s.cfg.Attachments.Attachment(ctx, ns, id)
	if err != nil {
		return profile.Attachment{}, s.missing(ctx, check, ns, attachmentError(id, err),
			identity.ActionProfileRead)
	}

	if err := onProfileID(ctx, check, ns, att.Profile(), identity.ActionProfileRead); err != nil {
		return profile.Attachment{}, err
	}

	return att, nil
}

// checkReads checks profile:open on each profile that the tagged revision of p
// reads.
func (s *Service) checkReads(ctx context.Context, check Check, p profile.Profile, tag profile.TagName) error {
	at := profile.At{Number: 0, Tag: tag}
	if tag == profile.TagLatest {
		at.Tag = ""
	}

	reads, err := s.cfg.Reads.ReadClosure(ctx, p.Namespace, p.ID, at)
	if err != nil {
		return fmt.Errorf("find the profiles that %s reads: %w", p.Name, err)
	}

	for i := range reads {
		read := &reads[i]
		if err := onProfile(ctx, check, *read, identity.ActionProfileOpen); err != nil {
			return fmt.Errorf("profile %s reads profile %s: %w", p.Name, read.Name, err)
		}
	}

	return nil
}

// attachmentError wraps err, the failure to read the attachment id. An
// attachment that does not exist gives ErrGone.
func attachmentError(id profile.AttachmentID, err error) error {
	if errors.Is(err, profile.ErrNotFound) {
		return fmt.Errorf("%w: %s", ErrGone, id)
	}

	return fmt.Errorf("get attachment %s: %w", id, err)
}

// missing answers err, the failure to find a thing of ns. For a thing that
// does not exist, that is damaged or that the request names wrong, it checks
// the actions on the namespace first. So a caller with no access gets a refusal
// and no text about the thing. The refusal names the namespace, and the refusal
// for a thing that exists names the kind of the thing.
func (s *Service) missing(
	ctx context.Context, check Check, ns namespace.Name, err error, actions ...identity.Action,
) error {
	if !errors.Is(err, profile.ErrNotFound) && !errors.Is(err, profile.ErrUnknownObject) &&
		!errors.Is(err, profile.ErrInvalid) {
		return err
	}

	for _, action := range actions {
		if denied := check(ctx, action, identity.NamespaceObject(ns)); denied != nil {
			return denied
		}
	}

	return err
}

// object finds the live object with the kind and the stable ID.
func (s *Service) object(
	ctx context.Context, ns namespace.Name, kind profile.AttachmentKind, id string,
) (identity.Object, error) {
	switch kind {
	case profile.AttachmentNamespace:
		if id != "" {
			return identity.Object{}, fmt.Errorf("%w: a namespace takes no object ID", profile.ErrInvalid)
		}

		return identity.NamespaceObject(ns), nil
	case profile.AttachmentCollection, profile.AttachmentUnit:
	default:
		return identity.Object{}, fmt.Errorf("%w: the kind is namespace, collection or unit", profile.ErrInvalid)
	}

	if !ident.Valid(id, maxObjectIDLength) {
		return identity.Object{}, fmt.Errorf("%w: the %s needs its stable ID", profile.ErrInvalid, kind)
	}

	obj, err := s.cfg.Objects.ObjectByID(ctx, ns, kind, id)
	if err != nil {
		return identity.Object{}, fmt.Errorf("find the %s: %w", kind, err)
	}

	// Defense in depth: the finder looks in the namespace only, and the store
	// checks the ID in the transaction of the write. This check stays so that
	// a finder with an error never gives an object of another namespace, or
	// another object, to the checks of the actions.
	gotKind, gotID, err := profile.AttachmentObjectKey(obj)
	if err != nil || gotKind != kind || gotID != id || obj.Namespace() != ns {
		return identity.Object{}, profile.ErrUnknownObject
	}

	return obj, nil
}

// onProfile checks actions on p, in order.
func onProfile(ctx context.Context, check Check, p profile.Profile, actions ...identity.Action) error {
	return onProfileID(ctx, check, p.Namespace, p.ID, actions...)
}

func onProfileID(
	ctx context.Context, check Check, ns namespace.Name, id profile.ID, actions ...identity.Action,
) error {
	obj, err := profile.ObjectOf(ns, id)
	if err != nil {
		return fmt.Errorf("object of profile %s: %w", id, err)
	}

	for _, action := range actions {
		if err := check(ctx, action, obj); err != nil {
			return err
		}
	}

	return nil
}

// recorded returns the check of the service itself. A refusal writes an audit
// entry with the outcome denied. If the entry fails, the answer holds both
// errors.
//
// Defense in depth: the route runs the same checks before the handler. This
// check stays at the point of use, so that a new caller of the service cannot
// skip it, and it does not rely on the route.
func (s *Service) recorded(a *profile.Actor) Check {
	return func(ctx context.Context, action identity.Action, obj identity.Object) error {
		err := s.cfg.Authorizer.Authorize(ctx, a.Principal, action, obj)
		if err == nil {
			return nil
		}

		err = fmt.Errorf("authorize %s on %s: %w", action, obj, err)
		if !errors.Is(err, identity.ErrDenied) {
			return err
		}

		return s.recordRefusal(ctx, a, action, obj, err)
	}
}

// recordRefusal writes the audit entry of the refusal err, and answers err. If
// the entry fails, the answer holds both errors.
func (s *Service) recordRefusal(
	ctx context.Context, a *profile.Actor, action identity.Action, obj identity.Object, err error,
) error {
	fence, fenceErr := s.fence(ctx, obj.Namespace())
	if fenceErr != nil {
		return errors.Join(err, fenceErr)
	}

	e := s.stamp(a, obj.Namespace(), action)
	e.Object = obj.String()
	e.Outcome = audit.OutcomeDenied

	if _, appendErr := s.cfg.Audit.Append(ctx, fence, e); appendErr != nil {
		return errors.Join(err, fmt.Errorf("record the refusal: %w", appendErr))
	}

	return err
}

// stamp makes an audit entry of the caller a.
func (s *Service) stamp(a *profile.Actor, ns namespace.Name, action identity.Action) audit.Entry {
	e := a.By
	e.At = s.cfg.Now().UTC()
	e.Namespace = ns
	e.Subject = a.Principal.Subject
	e.TokenID = a.Principal.TokenID
	e.Action = string(action)
	e.Kind = audit.KindChange
	e.Outcome = audit.OutcomeSuccess

	return e
}

// entry makes the audit entry of a write of att. The entry names the profile,
// the object and the attachment by stable ID.
func (s *Service) entry(a *profile.Actor, att profile.Attachment, reason string) audit.Entry {
	e := s.stamp(a, att.Namespace(), identity.ActionProfileAttach)
	e.Object = identity.NamespaceObject(att.Namespace()).String()
	e.ObjectID = string(att.Profile())
	e.Reason = reason

	kind, id := att.ObjectKey()
	e.Changes = []audit.Change{
		change("attachment", nil, string(att.ID())),
		change("object", nil, att.Object().String()),
		change("objectKind", nil, string(kind)),
		change("objectID", nil, id),
		change("tag", nil, string(att.Tag())),
		change("position", nil, strconv.Itoa(att.Position())),
	}

	return e
}

// damagedEntry makes the audit entry of a detach of the row at, which does not
// decode. It holds no value of the row.
func (s *Service) damagedEntry(a *profile.Actor, at profile.AttachmentAnchor, reason string) audit.Entry {
	e := s.stamp(a, at.Namespace, identity.ActionProfileAttach)
	e.Object = identity.NamespaceObject(at.Namespace).String()
	e.Reason = reason
	e.Changes = []audit.Change{change("attachment", nil, string(at.ID)), change("damaged", nil, "true")}

	return e
}

func change(key string, before *string, after string) audit.Change {
	return audit.Change{Key: key, Old: before, New: after, Layer: "", TakesEffect: ""}
}
