package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// openResolver holds the state of one open: the revisions read, the count of
// revisions, and the marks. Only Service.Open makes one, and it checks the
// actor, the ref, the paths, the consumer, the duration and the fence before
// it reads a revision.
type openResolver struct {
	svc      *Service
	actor    *Actor
	ns       namespace.Name
	ref      Ref
	consumer OpenConsumer
	// asked maps each asked joined path to its segments. Nil means all paths.
	asked    map[string][]string
	duration time.Duration
	// revisions counts the revisions that the open read.
	revisions int
	// visiting is the stack of the profiles of the current import chain, for
	// the cycle check.
	visiting []ID
	names    []string
	cache    map[profileRevision]*profileTree
	// budget is the bytes that the computed values of the open can still
	// take.
	budget int
	// paths is the budget for the paths that the trees of the open store.
	paths pathBudget
	// reads names each profile and revision that the open read, for the audit
	// entry.
	reads []profileRead
}

// profileRevision is one revision of one profile.
type profileRevision struct {
	id  ID
	rev int
}

// profileRead names one profile and revision that an open read.
type profileRead struct {
	id   ID
	name Name
	rev  int
}

// mergeLeaf is one leaf of an open tree.
type mergeLeaf struct {
	segments []string
	key      string
	value    any
	secret   bool
	never    bool
	// reach says which jobs can get the value. A leaf has no flag: a flag counts
	// only in the document that holds it.
	reach reach
	// computed is true for the result of an expression, so a secret can decide if the
	// value is null. A literal secret is there for each of its values.
	computed bool
	// optional says that a secret decides if the tree has the leaf: a computed value under
	// its path removes it, and a computed null does not.
	optional bool
	final    bool
	from     ID
	fromRev  int
	fromName Name
}

// newOpenResolver checks the actor, the ref, the paths, the consumer and the
// duration of in before any read.
func (s *Service) newOpenResolver(a *Actor, in OpenInput) (*openResolver, error) {
	if a == nil || a.Principal.Subject == "" {
		return nil, fmt.Errorf("%w: an open needs a caller", ErrInvalid)
	}

	if in.Namespace == "" {
		return nil, fmt.Errorf("%w: an open needs a namespace", ErrInvalid)
	}

	if in.Ref.ID == "" && in.Ref.Name == "" {
		return nil, fmt.Errorf("%w: an open needs a profile", ErrInvalid)
	}

	if len(in.Paths) > MaxSessionPaths {
		return nil, fmt.Errorf("%w: an open asks at most %d paths", ErrInvalid, MaxSessionPaths)
	}

	asked, err := parseAskedPaths(in.Paths)
	if err != nil {
		return nil, err
	}

	consumer, err := ParseOpenConsumer(string(in.Consumer))
	if err != nil {
		return nil, err
	}

	duration := in.Duration
	if duration == 0 {
		duration = DefaultSessionDuration
	}

	if duration < MinSessionDuration || duration > MaxSessionDuration {
		return nil, fmt.Errorf("%w: duration %s is outside %s to %s",
			ErrInvalid, duration, MinSessionDuration, MaxSessionDuration)
	}

	return &openResolver{
		svc: s, actor: a, ns: in.Namespace, ref: in.Ref, consumer: consumer,
		asked: nilIfEmpty(asked), duration: duration,
		revisions: 0, visiting: nil, names: nil, cache: map[profileRevision]*profileTree{},
		budget: MaxResultBytes, paths: pathBudget{left: MaxOpenPaths, text: MaxOpenPathBytes}, reads: nil,
	}, nil
}

// nilIfEmpty answers nil for an empty asked map: no paths list means all
// paths.
func nilIfEmpty(asked map[string][]string) map[string][]string {
	if len(asked) == 0 {
		return nil
	}

	return asked
}

// parseAskedPaths splits each asked joined path into segments.
func parseAskedPaths(paths []string) (map[string][]string, error) {
	asked := map[string][]string{}

	for _, p := range paths {
		// The same check as the session read: length, control characters and
		// segments, before any read or decrypt.
		if err := CheckOpenPath(p); err != nil {
			return nil, err
		}

		segs, err := splitOpenPath(p)
		if err != nil {
			return nil, err
		}

		asked[p] = segs
	}

	return asked, nil
}

// authorize checks that the caller may open: a job token never opens, and
// the caller needs profile:open on obj, the object of the root profile. A
// refusal writes one denied entry of the kind access and no value.
func (r *openResolver) authorize(ctx context.Context, obj identity.Object, root *Profile) error {
	if r.actor.Principal.Credential == identity.CredentialJobToken {
		return r.deny(ctx, root, fmt.Errorf("authorize %s: %w", identity.ActionProfileOpen, identity.ErrDenied))
	}

	if err := r.svc.requireOn(ctx, r.actor, obj, identity.ActionProfileOpen); err != nil {
		if errors.Is(err, identity.ErrDenied) {
			return r.deny(ctx, root, err)
		}

		return err
	}

	return nil
}

// recheck checks profile:open on the profile id again before the open reads
// a revision of it: the root profile and each profile that it imports. A
// grant that ends during a long open stops the open at the next read: it
// fails closed with identity.ErrDenied, and Open writes the denied entry.
func (r *openResolver) recheck(ctx context.Context, id ID) error {
	return r.svc.requireOpen(ctx, r.actor, r.ns, id)
}

// deny writes the entry of an open of root that denial refuses, and answers the
// error for the caller. A nil root is a profile that is not found: it has no entry,
// and the answer is the denial. The caller gives the profile that it read, so that
// no second read can stop the write of the entry.
func (r *openResolver) deny(ctx context.Context, root *Profile, denial error) error {
	if root == nil {
		return denial
	}

	return r.svc.refuseOpen(ctx, r.actor, r.ns, *root, denial)
}

// openAccessFixedChanges is the number of fixed changes of an access entry:
// consumer and paths, before one change for each profile and revision.
const openAccessFixedChanges = 2

// accessEntry makes the audit entry of one open: the kind access, the action
// profile:open, the consumer, each profile and revision that the open read,
// the asked paths, and no value.
func (s *Service) accessEntry(a *Actor, in OpenInput, root Profile, reads []profileRead) audit.Entry {
	e := s.entry(a, record{
		ns: in.Namespace, action: identity.ActionProfileOpen, id: root.ID, name: root.Name, rev: root.Latest,
		kind: audit.KindAccess, reason: "",
	})

	changes := make([]audit.Change, 0, len(reads)+openAccessFixedChanges)
	changes = append(changes, audit.Change{
		Key: "consumer", Old: nil, New: string(in.Consumer), Layer: "", TakesEffect: "",
	})

	paths := "all"
	if len(in.Paths) > 0 {
		if text, err := json.Marshal(in.Paths); err == nil {
			paths = string(text)
		}
	}

	changes = append(changes, audit.Change{Key: "paths", Old: nil, New: paths, Layer: "", TakesEffect: ""})

	// One change names every profile and revision that the open read: the
	// keys of an entry are unique.
	read := make([]string, 0, len(reads))
	for _, r := range reads {
		read = append(read, string(r.name)+"@"+itoa(r.rev))
	}

	changes = append(changes, audit.Change{
		Key: "profiles", Old: nil, New: strings.Join(read, ","), Layer: "", TakesEffect: "",
	})

	e.Changes = changes

	return e
}

// accessRefusedEntry makes the audit entry of a denied or refused open: the
// kind access with the outcome and no value.
func (s *Service) accessRefusedEntry(
	a *Actor, ns namespace.Name, root Profile, outcome audit.Outcome, reason string,
) audit.Entry {
	e := s.entry(a, record{
		ns: ns, action: identity.ActionProfileOpen, id: root.ID, name: root.Name, rev: 0,
		kind: audit.KindAccess, reason: reason,
	})
	e.Outcome = outcome

	return e
}

// refusalEntryTime is the longest time for the write of the entry of a refusal.
const refusalEntryTime = 5 * time.Second

// refused writes the entry e of a request that the service refuses with refusal,
// and answers the error for the caller. Each refusal with an entry goes through
// it, so all of them have one rule: a refusal that no audit log holds must not
// look like a normal one. When the write fails, the answer is that fault, with no
// text of the refusal, and the log gets a warning.
//
// The end of the request does not stop the write, so a caller cannot hide a
// refusal with a closed connection.
func (s *Service) refused(ctx context.Context, e audit.Entry, refusal error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refusalEntryTime)
	defer cancel()

	fence, err := s.fence(ctx, e.Namespace)
	if err != nil {
		return s.noRefusalEntry(ctx, e, err)
	}

	return s.refusedAt(ctx, fence, e, refusal)
}

// refusedAt is refused for a caller that has the fence and a context with a time
// limit.
func (s *Service) refusedAt(ctx context.Context, fence namespace.Fence, e audit.Entry, refusal error) error {
	if _, err := s.audit.Append(ctx, fence, e); err != nil {
		return s.noRefusalEntry(ctx, e, err)
	}

	return refusal
}

// errRefusalEntry is the fault of a refusal whose audit entry was not written.
var errRefusalEntry = errors.New("write the audit entry of a refusal")

// isRefusal reports whether err is one of the errors that refuse a request.
func isRefusal(err error) bool {
	return slices.ContainsFunc([]error{
		identity.ErrDenied, ErrInvalid, ErrNotFound, ErrConflict, ErrSchemaVersion, ErrLimit, ErrProvider,
		ErrNeverStore, ErrFinal, ErrReference, ErrUnfinished, ErrImportCycle, ErrFreshRequired, ErrInUse,
		ErrDeletionProtected, ErrFlagChange, ErrUnknownObject, ErrRetracted, ErrSecretVariable,
	}, func(refusal error) bool { return errors.Is(err, refusal) })
}

// noRefusalEntry answers fault, which stopped the write of the entry e of a
// refusal, and logs that the entry is missing. The line holds no value and no error
// text.
func (s *Service) noRefusalEntry(ctx context.Context, e audit.Entry, fault error) error {
	s.lostRefusal(ctx, identity.Action(e.Action), e.Outcome)

	// Defense in depth: the audit log and the namespaces answer no refusal. This
	// check does not rely on them, so a fault never answers as a refusal.
	if isRefusal(fault) {
		return errRefusalEntry
	}

	return fmt.Errorf("%w: %w", errRefusalEntry, fault)
}

// refuseOpen writes the audit entry of an open of root that is denied or refused
// with refusal, and answers the error for the caller. The entry has the kind access
// and the outcome, and no value.
func (s *Service) refuseOpen(
	ctx context.Context, a *Actor, ns namespace.Name, root Profile, refusal error,
) error {
	return s.refused(ctx, s.accessRefusedEntry(a, ns, root, refusalOutcome(refusal), ""), refusal)
}

// errOpenTime is the cause of the context of an open that took too long.
var errOpenTime = errors.New("the open took too long")

// resolveInTime resolves the root profile within MaxOpenTime, and returns
// ErrLimit after it. The size of a document does not limit the work of an open:
// many small expressions can each read all of the values.
func (r *openResolver) resolveInTime(ctx context.Context, root Profile) (*profileTree, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, MaxOpenTime, errOpenTime)
	defer cancel()

	tree, err := r.resolveRoot(ctx, root)
	if err == nil {
		// The last step can pass the time without a check of its own.
		err = ctx.Err()
	}

	// A denial stays a denial: its audit entry has another outcome.
	if err != nil && !errors.Is(err, identity.ErrDenied) && errors.Is(context.Cause(ctx), errOpenTime) {
		return nil, fmt.Errorf("%w: open of %s takes more than %s", ErrLimit, root.Name, MaxOpenTime)
	}

	if err != nil {
		return nil, fmt.Errorf("open of %s: %w", root.Name, err)
	}

	return tree, nil
}

// resolveRoot resolves the root profile and its imports.
func (r *openResolver) resolveRoot(ctx context.Context, root Profile) (*profileTree, error) {
	if err := r.recheck(ctx, root.ID); err != nil {
		return nil, err
	}

	rev, err := r.svc.store.Revision(ctx, r.ns, root.ID, At{Number: 0, Tag: ""})
	if err != nil {
		return nil, fmt.Errorf("read revision of %s: %w", root.Name, err)
	}

	if retractErr := refuseRetracted(rev, root.Name); retractErr != nil {
		return nil, retractErr
	}

	doc, err := ParseDocument(rev.Document)
	if err != nil {
		return nil, fmt.Errorf("stored revision %d of %s: %w", rev.Number, root.Name, err)
	}

	return r.resolveDoc(ctx, root, rev.Number, doc, 0)
}

// resolve resolves the revision at of the profile id at the given import depth
// and answers its tree. It computes each revision once: a second reach reads
// the cache.
func (r *openResolver) resolve(ctx context.Context, id ID, at At, depth int) (*profileTree, error) {
	if depth > MaxOpenDepth {
		return nil, fmt.Errorf("%w: imports are deeper than %d levels", ErrLimit, MaxOpenDepth)
	}

	if slices.Contains(r.visiting, id) {
		return nil, fmt.Errorf("%w: %s", ErrImportCycle, strings.Join(append(r.names, r.nameOf(id)), " -> "))
	}

	p, err := r.svc.store.Get(ctx, r.ns, RefByID(id))
	if err != nil {
		return nil, fmt.Errorf("get profile %s: %w", id, err)
	}

	if recheckErr := r.recheck(ctx, id); recheckErr != nil {
		return nil, recheckErr
	}

	rev, err := r.svc.store.Revision(ctx, r.ns, id, at)
	if err != nil {
		return nil, fmt.Errorf("read revision of %s: %w", p.Name, err)
	}

	if tree, ok := r.cache[profileRevision{id: id, rev: rev.Number}]; ok {
		return tree, nil
	}

	if retractErr := refuseRetracted(rev, p.Name); retractErr != nil {
		return nil, retractErr
	}

	doc, err := ParseDocument(rev.Document)
	if err != nil {
		return nil, fmt.Errorf("stored revision %d of %s: %w", rev.Number, p.Name, err)
	}

	return r.resolveDoc(ctx, p, rev.Number, doc, depth)
}

// nameOf names id for the cycle error: the name of the chain when known,
// else the ID.
func (r *openResolver) nameOf(id ID) string {
	for n, seen := range r.visiting {
		if seen == id && n < len(r.names) {
			return r.names[n]
		}
	}

	return string(id)
}

// resolveDoc merges the imports of doc in list order, then the own values of
// p, and computes each expression of the own tree.
func (r *openResolver) resolveDoc(
	ctx context.Context, p Profile, rev int, doc *Document, depth int,
) (*profileTree, error) {
	r.revisions++
	if r.revisions > MaxOpenRevisions {
		return nil, fmt.Errorf("%w: an open reads at most %d revisions", ErrLimit, MaxOpenRevisions)
	}

	if block := providerBlockOf(doc); block != "" {
		return nil, fmt.Errorf("%w: profile %q holds the provider block %q, which the open cannot run yet",
			ErrProvider, p.Name, block)
	}

	if hasChecks(doc) {
		return nil, fmt.Errorf("%w: profile %q holds checks, which the open cannot run yet", ErrInvalid, p.Name)
	}

	r.visiting = append(r.visiting, p.ID)
	r.names = append(r.names, string(p.Name))

	defer func() {
		r.visiting = r.visiting[:len(r.visiting)-1]
		r.names = r.names[:len(r.names)-1]
	}()

	merged, err := r.mergeImports(ctx, p, doc, depth)
	if err != nil {
		return nil, err
	}

	own, templates, err := r.ownLeaves(ctx, p, rev, doc)
	if err != nil {
		return nil, err
	}

	if err := merged.merge(ctx, own, p); err != nil {
		return nil, err
	}

	if err := r.computeTemplates(ctx, p, merged, templates); err != nil {
		return nil, err
	}

	r.cache[profileRevision{id: p.ID, rev: rev}] = merged
	r.reads = append(r.reads, profileRead{id: p.ID, name: p.Name, rev: rev})

	return merged, nil
}

// mergeImports resolves the imports of doc and merges them in list order.
func (r *openResolver) mergeImports(ctx context.Context, p Profile, doc *Document, depth int) (*profileTree, error) {
	merged := newProfileTree(&r.paths)

	imports, err := importsOf(doc)
	if err != nil {
		return nil, err
	}

	for _, item := range imports {
		imp, err := r.svc.store.Get(ctx, r.ns, RefByName(item.name))
		if err != nil {
			return nil, fmt.Errorf("get import %s of %s: %w", item.name, p.Name, err)
		}

		tree, err := r.resolve(ctx, imp.ID, item.at, depth+1)
		if err != nil {
			return nil, err
		}

		if err := merged.merge(ctx, tree, p); err != nil {
			return nil, err
		}
	}

	return merged, nil
}

// providerBlockOf answers the first provider block of doc, or "".
func providerBlockOf(doc *Document) string {
	blocks := mapGet(doc.root, topProviders)
	if blocks == nil || blocks.Kind != yaml.MappingNode || len(blocks.Content) == 0 {
		return ""
	}

	return blocks.Content[0].Value
}

// hasChecks reports whether doc holds a rule in checks.
func hasChecks(doc *Document) bool {
	checks := mapGet(doc.root, topChecks)

	return checks != nil && checks.Kind == yaml.SequenceNode && len(checks.Content) > 0
}

// openImport is one import of a document: a profile name and the revision that
// the item names.
type openImport struct {
	name Name
	at   At
}

// importsOf answers the imports of doc in list order. An item with no "@" and
// no "at" reads the newest revision.
//
// Defense in depth: the save refuses an item that asks for no merge too. This
// check stays because an earlier build or a restored backup can store one.
func importsOf(doc *Document) ([]openImport, error) {
	imports := mapGet(doc.root, topImports)
	if imports == nil {
		return nil, nil
	}

	out := make([]openImport, 0, len(imports.Content))

	for _, item := range imports.Content {
		ref, err := importReference(item)
		if err != nil {
			return nil, err
		}

		if err := checkMerged(item, ref.Name); err != nil {
			return nil, err
		}

		out = append(out, openImport{name: ref.Name, at: atOf(ref.At)})
	}

	return out, nil
}

// checkMergedImports refuses a document with an import that asks for no merge.
func checkMergedImports(doc *Document) error {
	imports := mapGet(doc.root, topImports)
	if imports == nil {
		return nil
	}

	for _, item := range imports.Content {
		if err := checkMerged(item, Name(importName(item))); err != nil {
			return err
		}
	}

	return nil
}

// checkMerged refuses the import item of the profile name when its key "merge"
// is not true: the open cannot keep an import out of the merge yet, and it
// never merges what the document keeps apart. It returns ErrInvalid.
func checkMerged(item *yaml.Node, name Name) error {
	if item.Kind != yaml.MappingNode {
		return nil
	}

	merge := mapGet(item, "merge")
	if merge == nil {
		return nil
	}

	// The decoder reads each YAML form of true. A null leaves on as false.
	var on bool
	if err := merge.Decode(&on); err != nil || !on {
		return fmt.Errorf("%w: the import %s has merge: false, which is not supported yet: remove the key merge",
			ErrInvalid, name)
	}

	return nil
}

// atOf returns the revision that the text after "@" names: a number, a tag, or
// the newest revision for no text. The caller checked the text.
func atOf(text string) At {
	if n, err := strconv.Atoi(text); err == nil {
		return At{Number: n, Tag: ""}
	}

	return At{Number: 0, Tag: TagName(text)}
}

// ownLeaves splits the values of doc into literal leaves and template
// leaves: a plain string that holds "${". A $secret entry is literal: the
// stored document holds $sealed values, which the open decrypts.
func (r *openResolver) ownLeaves(
	ctx context.Context, p Profile, rev int, doc *Document,
) (*profileTree, []templateLeaf, error) {
	plain, err := r.decryptSecrets(ctx, p, doc)
	if err != nil {
		return nil, nil, err
	}

	own, templates := newProfileTree(&r.paths), []templateLeaf{}

	for _, l := range doc.leaves {
		// Before the split, which copies the path.
		if err := r.paths.takeText(l.entry.Path); err != nil {
			return nil, nil, err
		}

		leaf := mergeLeaf{
			segments: splitJoined(l.entry.Path), key: l.entry.Path, value: nil, secret: l.entry.Secret,
			never: l.entry.NeverStore, reach: reachOf(l.entry.Access), computed: false, optional: false,
			final: l.entry.Final, from: p.ID, fromRev: rev, fromName: p.Name,
		}

		if l.entry.Secret {
			leaf.value = plain[l.entry.Path]

			if _, err := own.set(&leaf); err != nil {
				return nil, nil, err
			}

			continue
		}

		text, isText := l.entry.Value.(string)
		if isText && strings.Contains(text, "${") {
			templates = append(templates, templateLeaf{leaf: leaf, source: text})

			continue
		}

		leaf.value = l.entry.Value

		if _, err := own.set(&leaf); err != nil {
			return nil, nil, err
		}
	}

	return own, templates, nil
}

// decryptSecrets decrypts the sealed secrets of doc under the data key of p
// and answers them by path.
func (r *openResolver) decryptSecrets(
	ctx context.Context, p Profile, doc *Document,
) (map[string]string, error) {
	plain := map[string]string{}

	secrets, err := doc.Secrets()
	if err != nil {
		return nil, err
	}

	if len(secrets) == 0 {
		return plain, nil
	}

	sealed := make([][]byte, len(secrets))
	for i, sec := range secrets {
		sealed[i] = sec.Sealed
	}

	sc, err := scopeOf(r.ns, p.ID)
	if err != nil {
		return nil, err
	}

	opened, err := r.svc.sealer.Decrypt(ctx, sc, sealed)
	if err != nil {
		return nil, fmt.Errorf("open secrets of %s: %w", p.Name, err)
	}

	for i, sec := range secrets {
		plain[sec.Path] = string(opened[i])
	}

	return plain, nil
}

// splitJoined splits a joined path of an Entry back into segments.
func splitJoined(path string) []string {
	segs, err := splitOpenPath(path)
	if err != nil {
		return strings.Split(path, ".")
	}

	return segs
}

// templateLeaf is one plain value that holds "${".
type templateLeaf struct {
	leaf   mergeLeaf
	source string
}

// refuseRetracted refuses an open that reads a retracted revision. The
// service and the store never retract the newest revision, but an import can
// name an older one, and a restored backup can hold a retraction of the newest.
//
// Defense in depth: the retract of the service and of the store refuses the
// newest revision too; this check stays so that an open does not rely on
// them, and fails closed on a retraction that a restore brought. A restore
// can store a retraction with no replacement. A newer revision can exist
// by the time a person opens the retracted revision.
func refuseRetracted(rev Revision, name Name) error {
	if rev.Retracted != nil && rev.Retracted.Replacement == 0 {
		return fmt.Errorf(
			"%w: revision %d of %s is retracted: use a revision that is not retracted or save a new revision",
			ErrInvalid,
			rev.Number,
			name,
		)
	}

	if rev.Retracted != nil {
		return fmt.Errorf("%w: revision %d of %s is retracted: roll back to a revision that is not retracted",
			ErrInvalid, rev.Number, name)
	}

	return nil
}

// lostRefusal logs and counts the entry of a refusal that was not written. The
// warning holds no value and no error text, because they can hold data of the store.
func (s *Service) lostRefusal(ctx context.Context, action identity.Action, outcome audit.Outcome) {
	s.logger.WarnContext(ctx, "profile: the audit entry of a refusal was not written",
		slog.String("action", string(action)), slog.String("outcome", string(outcome)))

	if s.onLostRefusal != nil {
		s.onLostRefusal()
	}
}
