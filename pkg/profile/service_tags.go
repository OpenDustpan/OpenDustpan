package profile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/execution"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// tagChange is the content of a write of one tag: the revision that the tag
// names after the write. A Revision of 0 deletes the tag.
type tagChange struct {
	Name     TagName
	Revision int
	Reason   string
	// flags are the flags that the move sets or clears.
	flags []flagChange
}

// latestTag is the tag latest of p, which names its newest revision.
func latestTag(p Profile) Tag {
	return Tag{Name: TagLatest, Revision: p.Latest, UpdatedBy: "", UpdatedAt: p.UpdatedAt}
}

// Tags reads the tags of a profile: latest first, then the other tags by
// name. It needs profile:read.
func (s *Service) Tags(ctx context.Context, a *Actor, t Target) (Profile, []Tag, error) {
	p, err := s.Get(ctx, a, t)
	if err != nil {
		return Profile{}, nil, err
	}

	tags, err := s.store.Tags(ctx, t.Namespace, p.ID)
	if err != nil {
		return Profile{}, nil, fmt.Errorf("read tags of %s: %w", p.Name, err)
	}

	return p, append([]Tag{latestTag(p)}, tags...), nil
}

// Tag reads one tag of a profile. It needs profile:read. ErrNotFound for a
// tag that does not exist.
func (s *Service) Tag(ctx context.Context, a *Actor, t Target, name TagName) (Profile, Tag, error) {
	name, err := ParseTagName(string(name))
	if err != nil {
		return Profile{}, Tag{}, err
	}

	p, tags, err := s.Tags(ctx, a, t)
	if err != nil {
		return Profile{}, Tag{}, err
	}

	for _, tag := range tags {
		if tag.Name == name {
			return p, tag, nil
		}
	}

	return Profile{}, Tag{}, fmt.Errorf("%w: profile %s has no tag %s", ErrNotFound, p.Name, name)
}

// SetTag creates, moves or deletes a tag of a profile. It needs
// profile:write. A tag that moves to a revision whose document makes a
// routing change against the revision before also needs profile:open: a new
// tag compares against an empty document, as a create does. A refusal of
// profile:open writes an audit entry with the outcome denied. Nobody moves or
// deletes latest. A write that names the revision that the tag names already
// changes nothing and writes no entry. A revision of 0 deletes the tag. The
// reason of the audit entry is a.By.Reason.
func (s *Service) SetTag(
	ctx context.Context, a *Actor, t Target, name TagName, revision int,
) (Profile, Tag, error) {
	in := tagChange{Name: name, Revision: revision, Reason: a.By.Reason, flags: nil}

	p, err := s.findAuthorized(ctx, a, t, identity.ActionProfileWrite)
	if err != nil {
		return Profile{}, Tag{}, err
	}

	if checkErr := checkTagChange(in); checkErr != nil {
		return Profile{}, Tag{}, checkErr
	}

	from, err := s.currentTag(ctx, p, in.Name)
	if err != nil {
		return Profile{}, Tag{}, err
	}

	if from.Revision == in.Revision {
		if from.Revision == 0 {
			return Profile{}, Tag{}, fmt.Errorf("%w: profile %s has no tag %s", ErrNotFound, p.Name, in.Name)
		}

		return p, from, nil
	}

	if in.Revision > 0 {
		if in.flags, err = s.checkMove(ctx, a, p, from.Revision, in.Revision); err != nil {
			return Profile{}, Tag{}, err
		}
	}

	return s.writeTag(ctx, a, p, from.Revision, in)
}

// checkTagChange checks a tag write before the service reads the store.
// Defense in depth: the store refuses latest and a bad name too; this check
// stays so that the service answers before any read, and does not rely on
// the store.
func checkTagChange(in tagChange) error {
	name, err := ParseTagName(string(in.Name))
	if err != nil {
		return err
	}

	if name == TagLatest {
		return fmt.Errorf("%w: nobody moves or deletes the tag latest: it always names the newest revision",
			ErrInvalid)
	}

	if in.Revision < 0 {
		return fmt.Errorf("%w: revision %d: name a revision of 1 or more", ErrInvalid, in.Revision)
	}

	if err = audit.ValidateReason(in.Reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

// currentTag answers the tag name of p, with Revision 0 when it does not
// exist.
func (s *Service) currentTag(ctx context.Context, p Profile, name TagName) (Tag, error) {
	tags, err := s.store.Tags(ctx, p.Namespace, p.ID)
	if err != nil {
		return Tag{}, fmt.Errorf("read tags of %s: %w", p.Name, err)
	}

	for _, tag := range tags {
		if tag.Name == name {
			return tag, nil
		}
	}

	return Tag{Name: name, Revision: 0, UpdatedBy: "", UpdatedAt: p.UpdatedAt}, nil
}

// checkMove checks the right to move a tag from the revision from to the revision
// to, as authorizeChange does for a save, and returns the flags that the move sets
// or clears. A from of 0 compares against an empty document. The revision to must
// not be retracted: ErrInvalid.
func (s *Service) checkMove(ctx context.Context, a *Actor, p Profile, from, to int) ([]flagChange, error) {
	after, err := s.openableDocument(ctx, p, to)
	if err != nil {
		return nil, err
	}

	var before *Document

	if from > 0 {
		if before, err = s.revisionDocument(ctx, p, from); err != nil {
			return nil, err
		}
	}

	return s.authorizeChange(ctx, a, documentChange{
		p: p, before: before, after: after, arrived: arrival{plain: nil, noID: nil},
	})
}

// openableDocument reads and parses revision number of p, and refuses a
// retracted revision with ErrInvalid: nobody opens, imports, tags or rolls
// back to it.
func (s *Service) openableDocument(ctx context.Context, p Profile, number int) (*Document, error) {
	r, err := s.store.Revision(ctx, p.Namespace, p.ID, At{Number: number, Tag: ""})
	if err != nil {
		return nil, fmt.Errorf("read revision %d of %s: %w", number, p.Name, err)
	}

	if r.Retracted != nil {
		return nil, fmt.Errorf("%w: revision %d of %s is retracted: name a revision that is not retracted",
			ErrInvalid, number, p.Name)
	}

	doc, err := ParseDocument(r.Document)
	if err != nil {
		return nil, fmt.Errorf("stored revision %d of %s: %w", number, p.Name, err)
	}

	return doc, nil
}

// revisionDocument reads and parses revision number of p. A revision that
// does not exist is ErrNotFound.
func (s *Service) revisionDocument(ctx context.Context, p Profile, number int) (*Document, error) {
	r, err := s.store.Revision(ctx, p.Namespace, p.ID, At{Number: number, Tag: ""})
	if err != nil {
		return nil, fmt.Errorf("read revision %d of %s: %w", number, p.Name, err)
	}

	doc, err := ParseDocument(r.Document)
	if err != nil {
		return nil, fmt.Errorf("stored revision %d of %s: %w", number, p.Name, err)
	}

	return doc, nil
}

// refuse writes the audit entry of a change of p that needs the actions of
// missing, which the caller does not hold, and answers err as deny does. The
// entry has the first action, and it names each other one as a change.
func (s *Service) refuse(ctx context.Context, a *Actor, p Profile, missing []identity.Action, err error) error {
	return s.deny(ctx, a, record{
		ns: p.Namespace, action: missing[0], id: p.ID, name: p.Name, rev: 0, kind: audit.KindChange, reason: "",
	}, missing[1:], err)
}

// refuseDocument answers err, the refusal of a document of the profile name
// with the ID id. A refused execution block writes an audit entry first,
// because someone tried to give commands to jobs. The entry has a fixed reason
// and no text of the block. Another document that is not valid writes no entry.
func (s *Service) refuseDocument(
	ctx context.Context, a *Actor, ns namespace.Name, who profileRef, err error,
) error {
	var reason string

	switch {
	case errors.Is(err, execution.ErrLimit):
		reason = "the execution block is above the limit"
	case errors.Is(err, execution.ErrInvalid):
		reason = "the execution block is not valid"
	default:
		return err
	}

	return s.deny(ctx, a, record{
		ns: ns, action: identity.ActionProfileWrite, id: who.id, name: who.name, rev: 0, kind: audit.KindChange,
		reason: reason,
	}, nil, err)
}

// profileRef is the ID and the name of a profile. The ID is empty when a create
// failed before the server made one.
type profileRef struct {
	id   ID
	name Name
}

// deny writes the audit entry of r with the outcome denied, and answers err. The
// entry names each action of also, which the change needs too. If the entry
// cannot be written, the change stays refused and the log has the cause: the
// answer goes to the caller, and the text of a store must not.
func (s *Service) deny(ctx context.Context, a *Actor, r record, also []identity.Action, err error) error {
	fence, fenceErr := s.fence(ctx, r.ns)
	if fenceErr != nil {
		s.logDenial(ctx, r, fenceErr)

		return err
	}

	e := s.entry(a, r)
	e.Outcome = audit.OutcomeDenied

	for _, action := range also {
		e.Changes = append(e.Changes,
			audit.Change{Key: "also needs", Old: nil, New: string(action), Layer: "", TakesEffect: ""})
	}

	if _, appendErr := s.audit.Append(ctx, fence, e); appendErr != nil {
		s.logDenial(ctx, r, appendErr)
	}

	return err
}

// logDenial logs that the audit entry of a refused change was not written.
func (s *Service) logDenial(ctx context.Context, r record, cause error) {
	s.logger.ErrorContext(ctx, "record a refused change of a profile", slog.String("namespace", r.ns.String()),
		slog.String("profile", string(r.name)), slog.String("action", string(r.action)),
		slog.String("error", cause.Error()))
}

// writeTag stores the move of the tag in.Name of p from the revision from,
// with its audit entry, and sends the notification.
func (s *Service) writeTag(ctx context.Context, a *Actor, p Profile, from int, in tagChange) (Profile, Tag, error) {
	fence, err := s.fence(ctx, p.Namespace)
	if err != nil {
		return Profile{}, Tag{}, err
	}

	at := s.now().UTC()
	move := TagMove{
		Namespace: p.Namespace, Profile: p.ID, Name: in.Name, From: from, To: in.Revision,
		By: a.Principal.Subject, At: at,
	}

	e := s.entry(a, record{
		ns: p.Namespace, action: identity.ActionProfileWrite, id: p.ID, name: p.Name, rev: in.Revision,
		kind: audit.KindChange, reason: in.Reason,
	})
	e.Changes = append(e.Changes, tagAuditChange(in.Name, from, in.Revision))

	if err = s.store.SetTag(ctx, move, fence, append([]audit.Entry{e}, flagEntries(&e, in.flags)...)); err != nil {
		return Profile{}, Tag{}, fmt.Errorf("set tag %s of %s: %w", in.Name, p.Name, err)
	}

	s.notify(ctx, &notice{
		typ: notify.ProfileTagChanged, p: p, subject: a.Principal.Subject,
		summary: tagSummary(p, in.Name, from, in.Revision),
		dedupe: string(in.Name) + ":" + itoa(from) + ":" + itoa(in.Revision) + ":" +
			at.Format("20060102T150405.000000000Z"),
		attrs: map[string]string{"tag": string(in.Name), "from": itoa(from), "to": itoa(in.Revision)},
	})

	return p, Tag{Name: in.Name, Revision: in.Revision, UpdatedBy: move.By, UpdatedAt: at}, nil
}

// tagAuditChange is the change of a tag in an audit entry: the revision
// before and after, with no old value for a new tag and an empty new value
// for a deleted tag.
func tagAuditChange(name TagName, from, to int) audit.Change {
	c := audit.Change{Key: "tag " + string(name), Old: nil, New: "", Layer: "", TakesEffect: ""}

	if from > 0 {
		old := itoa(from)
		c.Old = &old
	}

	if to > 0 {
		c.New = itoa(to)
	}

	return c
}

// tagSummary is the summary of the notification of a tag change.
func tagSummary(p Profile, name TagName, from, to int) string {
	where := "profile " + string(p.Name) + " in namespace " + p.Namespace.String()

	switch {
	case from == 0:
		return "Tag " + string(name) + " of " + where + " was created at revision " + itoa(to) + "."
	case to == 0:
		return "Tag " + string(name) + " of " + where + " was deleted. It named revision " + itoa(from) + "."
	default:
		return "Tag " + string(name) + " of " + where + " moved from revision " + itoa(from) + " to revision " +
			itoa(to) + "."
	}
}
