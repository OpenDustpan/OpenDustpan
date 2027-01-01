package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// OpenInput is one open of a profile.
type OpenInput struct {
	Namespace namespace.Name
	Ref       Ref
	// Paths are the joined paths that the open answers. Empty means all.
	Paths []string
	// Consumer is api, console or pulumi.
	Consumer OpenConsumer
	// Duration is the life of the session. Zero means DefaultSessionDuration.
	Duration time.Duration
}

// Opened is the answer of an open: the session ID and its end. It never
// holds a value.
type Opened struct {
	SessionID string
	ExpiresAt time.Time
}

// SessionData is the answer of a session read: the plain values by joined
// path.
type SessionData struct {
	// Values holds the plain value of each path.
	Values map[string]any
	// Secrets marks the paths that hold a secret.
	Secrets map[string]bool
}

// sessionLeaf is one value of a session payload.
type sessionLeaf struct {
	Value  any  `json:"value"`
	Secret bool `json:"secret,omitempty"`
}

// sessionPayload is the sealed answer of an open.
type sessionPayload struct {
	Values map[string]sessionLeaf `json:"values"`
	// Profiles are the IDs of the profiles that the open read, the root
	// profile too. Each read of the session checks the action on each.
	Profiles []ID `json:"profiles"`
}

// Open checks profile:open on the root profile, merges the root profile with
// its imports, seals the result with the data key of the root profile and
// stores one session. It answers the session ID and its end, never a value.
// It writes one audit entry of the kind access. A denial and a refusal write
// one entry with the outcome and no value.
func (s *Service) Open(ctx context.Context, a *Actor, in OpenInput) (Opened, error) {
	resolver, err := s.newOpenResolver(a, in)
	if err != nil {
		return Opened{}, err
	}

	rootRef, obj, err := s.openRoot(ctx, in)
	if err != nil {
		return Opened{}, err
	}

	if authErr := resolver.authorize(ctx, obj, rootRef); authErr != nil {
		return Opened{}, authErr
	}

	fence, err := s.fence(ctx, in.Namespace)
	if err != nil {
		return Opened{}, err
	}

	if rootRef == nil {
		return Opened{}, fmt.Errorf("get profile %s: %w", in.Ref, ErrNotFound)
	}

	root := *rootRef

	tree, err := resolver.resolveInTime(ctx, root)
	if err != nil {
		return Opened{}, s.refuseOpen(ctx, a, in.Namespace, root, err)
	}

	values, err := resolver.selectPaths(tree, root)
	if err != nil {
		return Opened{}, s.refuseOpen(ctx, a, in.Namespace, root, err)
	}

	text, err := json.Marshal(sessionPayload{Values: values, Profiles: readIDs(resolver.reads)})
	if err != nil {
		return Opened{}, s.refuseOpen(ctx, a, in.Namespace, root, fmt.Errorf("encode open of %s: %w", root.Name, err))
	}

	if len(text) > MaxResultBytes {
		return Opened{}, s.refuseOpen(
			ctx,
			a,
			in.Namespace,
			root,
			fmt.Errorf("%w: open of %s has %d bytes, the limit is %d",
				ErrLimit, root.Name, len(text), MaxResultBytes),
		)
	}

	o := openStore{fence: fence, root: root, duration: resolver.duration, reads: resolver.reads}

	return s.storeOpen(ctx, a, in, o, text)
}

// readIDs answers the ID of each profile in reads, once.
func readIDs(reads []profileRead) []ID {
	out := make([]ID, 0, len(reads))

	for _, read := range reads {
		if !slices.Contains(out, read.id) {
			out = append(out, read.id)
		}
	}

	return out
}

// refusalOutcome answers the outcome of the entry of a refused open: denied
// for a grant that ended during the open, failure for the rest.
func refusalOutcome(err error) audit.Outcome {
	if errors.Is(err, identity.ErrDenied) {
		return audit.OutcomeDenied
	}

	return audit.OutcomeFailure
}

// openStore is what Open hands to storeOpen: the fence, the root profile, the
// life of the session and the profiles that the open read.
type openStore struct {
	fence    namespace.Fence
	root     Profile
	duration time.Duration
	reads    []profileRead
}

// storeOpen seals text and stores the session with its audit entry. A
// failure writes one entry with the outcome failure and no value.
func (s *Service) storeOpen(
	ctx context.Context, a *Actor, in OpenInput, o openStore, text []byte,
) (Opened, error) {
	fence, root := o.fence, o.root
	now := s.now().UTC()
	expiry := now.Add(o.duration)

	sealed, err := s.sealOpen(ctx, in.Namespace, root.ID, text)
	if err != nil {
		return Opened{}, s.refuseOpen(ctx, a, in.Namespace, root, err)
	}

	sess, err := NewSession(SessionParams{
		ID: NewSessionID(), Namespace: in.Namespace, Root: root.ID,
		Owner: PrincipalOwner(a.Principal.Subject), Consumer: in.Consumer, Paths: in.Paths,
		Sealed: sealed, CreatedAt: now, ExpiresAt: expiry,
	})
	if err != nil {
		return Opened{}, s.refuseOpen(ctx, a, in.Namespace, root, fmt.Errorf("make session of %s: %w", root.Name, err))
	}

	entry := s.accessEntry(a, in, root, o.reads)

	if err = s.sessions.Put(ctx, sess, fence, []audit.Entry{entry}); err != nil {
		return Opened{}, fmt.Errorf("store open of %s: %w", root.Name, err)
	}

	return Opened{SessionID: sess.ID(), ExpiresAt: expiry}, nil
}

// sealOpen seals the answer of an open under the data key of the root
// profile. A seal error fails closed and names no value.
func (s *Service) sealOpen(
	ctx context.Context, ns namespace.Name, root ID, text []byte,
) ([]byte, error) {
	sc, err := scopeOf(ns, root)
	if err != nil {
		return nil, err
	}

	out, err := s.sealer.Encrypt(ctx, sc, [][]byte{text})
	if err != nil {
		return nil, fmt.Errorf("seal open: %w", err)
	}

	if len(out) != 1 {
		return nil, fmt.Errorf("%w: sealer returned %d values for 1 open", ErrInvalid, len(out))
	}

	return out[0], nil
}

// openRoot reads the root profile of an open and returns the object that the
// open checks: the object of the root profile, and the namespace with a nil
// profile when no live profile has the name or the ID. It returns the store
// errors.
func (s *Service) openRoot(ctx context.Context, in OpenInput) (*Profile, identity.Object, error) {
	root, err := s.store.Get(ctx, in.Namespace, in.Ref)
	if errors.Is(err, ErrNotFound) {
		return nil, identity.NamespaceObject(in.Namespace), nil
	}

	if err != nil {
		return nil, identity.Object{}, fmt.Errorf("get profile %s: %w", in.Ref, err)
	}

	obj, err := ObjectOf(in.Namespace, root.ID)
	if err != nil {
		return nil, identity.Object{}, err
	}

	return &root, obj, nil
}

// ReadSession checks profile:open again and answers the values of the live
// session id for the principal that opened it, or one path of it. A read
// writes no audit entry. A read after the grant ended answers a denial and
// deletes the session.
func (s *Service) ReadSession(
	ctx context.Context, a *Actor, ns namespace.Name, id string, paths []string,
) (SessionData, error) {
	if a == nil || a.Principal.Subject == "" {
		return SessionData{}, fmt.Errorf("%w: an open session read needs a caller", ErrInvalid)
	}

	if a.Principal.Credential == identity.CredentialJobToken {
		return SessionData{}, s.denySessionRead(ctx, a, ns, id)
	}

	// Defense in depth: the store reads an ID that is not a session ID as
	// not found too; this check stays so that a hostile ID never reaches it.
	sid, idErr := ParseSessionID(id)
	if idErr != nil {
		return SessionData{}, fmt.Errorf("open session %q: %w", id, ErrNotFound)
	}

	id = sid

	if err := checkReadPaths(paths); err != nil {
		return SessionData{}, err
	}

	owner := PrincipalOwner(a.Principal.Subject)

	sess, getErr := s.sessions.Get(ctx, ns, id, owner, s.now().UTC())

	// A failed read of the store is no denial: it must not end a session that
	// the caller may still read.
	if getErr != nil && !errors.Is(getErr, ErrNotFound) {
		return SessionData{}, fmt.Errorf("read open session: %w", getErr)
	}

	// The check names the root profile of the session, and the namespace
	// when there is no session.
	var root *ID
	if getErr == nil {
		r := sess.Root()
		root = &r
	}

	if err := s.authorizeSessionRead(ctx, a, ns, id, root); err != nil {
		return SessionData{}, err
	}

	if getErr != nil {
		return SessionData{}, fmt.Errorf("read open session: %w", getErr)
	}

	return s.readAuthorized(ctx, a, sess, paths)
}

// readAuthorized opens the sealed answer of sess, checks each profile that it
// names and answers the values at paths.
func (s *Service) readAuthorized(ctx context.Context, a *Actor, sess Session, paths []string) (SessionData, error) {
	payload, err := s.openPayload(ctx, sess.Namespace(), sess)
	if err != nil {
		return SessionData{}, err
	}

	if err := s.authorizeSessionProfiles(ctx, a, sess, payload.Profiles); err != nil {
		return SessionData{}, err
	}

	return selectSessionValues(payload, paths)
}

// checkReadPaths checks the count and the text of the paths of a read.
func checkReadPaths(paths []string) error {
	if len(paths) > MaxSessionPaths {
		return fmt.Errorf("%w: a read asks at most %d paths", ErrInvalid, MaxSessionPaths)
	}

	for _, p := range paths {
		if err := CheckOpenPath(p); err != nil {
			return err
		}
	}

	return nil
}

// authorizeSessionProfiles checks profile:open on each profile that the open
// of sess read. The session holds values of each of them, so a grant that
// ended on one import ends the session. A payload that names no profile, or
// that does not name the root profile, is not valid. A denial deletes the
// session.
func (s *Service) authorizeSessionProfiles(ctx context.Context, a *Actor, sess Session, profiles []ID) error {
	if !slices.Contains(profiles, sess.Root()) {
		return fmt.Errorf("open session: the stored answer names no root profile: %w", ErrInvalid)
	}

	for _, id := range profiles {
		if err := s.authorizeSessionRead(ctx, a, sess.Namespace(), sess.ID(), &id); err != nil {
			return err
		}
	}

	return nil
}

// EndDeniedSession deletes the open session id of the caller a after another
// layer refused its read with identity.ErrDenied, and writes the denied entry.
// It changes nothing for a session that a does not own or that does not read.
// It returns the fault that stopped the write of the entry. The caller then answers
// that fault, and else the denial.
func (s *Service) EndDeniedSession(ctx context.Context, a *Actor, ns namespace.Name, id string) error {
	if a == nil || a.Principal.Subject == "" {
		return nil
	}

	// Defense in depth: the store reads an ID that is not a session ID as not
	// found too; this check stays so that a hostile ID never reaches it.
	if sid, err := ParseSessionID(id); err == nil {
		return s.endSession(ctx, a, ns, sid)
	}

	return nil
}

// authorizeSessionRead checks profile:open for a read of the session id.
// The check names the root profile root of the session. With no session
// (root is nil) it names the namespace, so a caller with no access gets the
// refusal first and learns nothing. A denial deletes the session.
func (s *Service) authorizeSessionRead(ctx context.Context, a *Actor, ns namespace.Name, id string, root *ID) error {
	obj := identity.NamespaceObject(ns)

	if root != nil {
		var err error
		if obj, err = ObjectOf(ns, *root); err != nil {
			return err
		}
	}

	if err := s.requireOn(ctx, a, obj, identity.ActionProfileOpen); err != nil {
		if errors.Is(err, identity.ErrDenied) {
			return s.denySessionRead(ctx, a, ns, id)
		}

		return err
	}

	return nil
}

// endSessionTimeout is the limit for the delete of a session after a denial.
const endSessionTimeout = 10 * time.Second

// reasonSessionEnded is the reason of the entry of a refused read. It tells
// this entry from the entry that a refused check writes.
const reasonSessionEnded = "the server deletes the open session after a denied read"

// reasonSessionNotEnded is the reason of the entry when the delete failed.
const reasonSessionNotEnded = "the server could not delete the open session after a denied read"

// reasonSessionGone is the reason of the entry when the session ended between
// the read and the delete, for example through another denied read.
const reasonSessionGone = "the open session ended before the denied read could delete it"

// denySessionRead ends the session after a refused read and answers the denial, or
// the fault that stopped the write of its entry.
func (s *Service) denySessionRead(ctx context.Context, a *Actor, ns namespace.Name, id string) error {
	if err := s.endSession(ctx, a, ns, id); err != nil {
		return err
	}

	return fmt.Errorf("authorize %s: %w", identity.ActionProfileOpen, identity.ErrDenied)
}

// endSession deletes the session after a refused read. The delete and the denied
// entry share one transaction. A session that does not read has no entry and no
// delete. It answers the fault that stopped the write of the entry, and nil when the
// entry is written. The log names the step that failed. No value leaves.
func (s *Service) endSession(ctx context.Context, a *Actor, ns namespace.Name, id string) error {
	// A client that disconnects must not keep the session alive.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endSessionTimeout)
	defer cancel()

	owner := PrincipalOwner(a.Principal.Subject)

	// The read names the root profile of the entry before the delete: after
	// the delete the session reads as not found.
	sess, err := s.sessions.Get(ctx, ns, id, owner, s.now().UTC())
	if errors.Is(err, ErrNotFound) {
		return nil
	}

	var root Profile

	if err != nil {
		s.warnSessionStays(ctx, "read the session")

		return s.noRefusalEntry(ctx, s.accessRefusedEntry(a, ns, root, audit.OutcomeDenied, ""), err)
	}

	root, err = s.store.Get(ctx, ns, RefByID(sess.Root()))
	if err != nil {
		// A deleted profile has no live name, and a failed read gives none.
		// The session must end all the same, so the entry names the ID.
		root.ID, root.Name = sess.Root(), Name(sess.Root())
	}

	entry := s.accessRefusedEntry(a, ns, root, audit.OutcomeDenied, reasonSessionEnded)

	fence, err := s.fence(ctx, ns)
	if err != nil {
		s.warnSessionStays(ctx, "read the namespace")

		return s.noRefusalEntry(ctx, entry, err)
	}

	// Defense in depth: the store deletes only the session of the owner in
	// the namespace, so a refused read cannot remove a session of another
	// owner or namespace.
	delErr := s.sessions.Delete(ctx, id, owner, fence, []audit.Entry{entry})
	if delErr == nil {
		return nil
	}

	// The delete and its entry share one transaction, so a failed delete wrote no
	// entry. The denial still needs its record: write it alone, with the reason.
	reason := reasonSessionGone
	if !errors.Is(delErr, ErrNotFound) {
		s.warnSessionStays(ctx, "delete the session")

		reason = reasonSessionNotEnded
	}

	// The delete may have used its whole deadline or lost the namespace
	// fence. Give the separate audit write its own deadline and fence.
	return s.refused(ctx, s.accessRefusedEntry(a, ns, root, audit.OutcomeDenied, reason), nil)
}

// warnSessionStays logs the step that failed at the end of a session. Each read
// of the session checks the grants again, so the session gives no value. The
// line holds no error text, because it can hold data of the store.
func (s *Service) warnSessionStays(ctx context.Context, step string) {
	s.logger.LogAttrs(ctx, slog.LevelWarn, "profile: could not end an open session after a denied read",
		slog.String("step", step))
}

// openPayload opens the sealed answer of sess.
func (s *Service) openPayload(ctx context.Context, ns namespace.Name, sess Session) (sessionPayload, error) {
	var none sessionPayload

	sc, err := scopeOf(ns, sess.Root())
	if err != nil {
		return none, err
	}

	plain, err := s.sealer.Decrypt(ctx, sc, [][]byte{sess.Sealed()})
	if err != nil || len(plain) != 1 {
		return none, fmt.Errorf("open session: %w", errOrInvalid(err))
	}

	var payload sessionPayload
	if err = json.Unmarshal(plain[0], &payload); err != nil {
		return none, fmt.Errorf("open session: stored answer is not valid: %w", ErrInvalid)
	}

	return payload, nil
}

// selectSessionValues answers the values of payload at paths, or all of them.
func selectSessionValues(payload sessionPayload, paths []string) (SessionData, error) {
	out := SessionData{Values: map[string]any{}, Secrets: map[string]bool{}}

	if len(paths) == 0 {
		for path, leaf := range payload.Values {
			out.Values[path], out.Secrets[path] = leaf.Value, leaf.Secret
		}

		return out, nil
	}

	for _, p := range paths {
		leaf, ok := payload.Values[p]
		if !ok {
			return SessionData{}, fmt.Errorf("open session: path %q: %w", p, ErrNotFound)
		}

		out.Values[p], out.Secrets[p] = leaf.Value, leaf.Secret
	}

	return out, nil
}

// errOrInvalid answers err, or ErrInvalid when err is nil.
func errOrInvalid(err error) error {
	if err != nil {
		return err
	}

	return ErrInvalid
}

// CheckOpenPath checks one joined path of an open or a session read: 1 to
// MaxSessionPathBytes bytes, no control character (C0, DEL or C1) and no
// invalid byte, and valid segments. It returns ErrInvalid otherwise. The
// handler calls it too, so that both layers share one rule.
func CheckOpenPath(path string) error {
	if path == "" {
		return fmt.Errorf("%w: a path is not empty", ErrInvalid)
	}

	if len(path) > MaxSessionPathBytes {
		return fmt.Errorf("%w: a path has at most %d bytes", ErrInvalid, MaxSessionPathBytes)
	}

	if hasControl(path) {
		return fmt.Errorf("%w: path %q holds a control character", ErrInvalid, path)
	}

	if _, err := splitOpenPath(path); err != nil {
		return err
	}

	return nil
}

// splitOpenPath splits a joined path into segments. A "." or a "\" in a key
// is written with a leading "\".
func splitOpenPath(path string) ([]string, error) {
	var (
		segs    []string
		current strings.Builder
	)

	escaped := false

	for _, r := range path {
		switch {
		case escaped:
			if r != '.' && r != '\\' {
				return nil, fmt.Errorf("%w: path %q escapes %q", ErrInvalid, path, r)
			}

			current.WriteRune(r)

			escaped = false
		case r == '\\':
			escaped = true
		case r == '.':
			segs = append(segs, current.String())
			current.Reset()
		default:
			current.WriteRune(r)
		}
	}

	if escaped {
		return nil, fmt.Errorf("%w: path %q ends in an escape", ErrInvalid, path)
	}

	segs = append(segs, current.String())

	if slices.Contains(segs, "") {
		return nil, fmt.Errorf("%w: path %q holds an empty segment", ErrInvalid, path)
	}

	return segs, nil
}
