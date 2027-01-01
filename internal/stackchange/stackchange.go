// Package stackchange reads what an import or a restore changes in the state of
// a Pulumi stack, so that a gate can decide on the resources that the write
// removes. It reads the current state and the new state, and it writes nothing.
package stackchange

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/stack"
)

// MaxResources is the largest count of resources that the read accepts in one
// deployment. A deployment above it fails with ErrTooManyResources: the read
// refuses it and never cuts it, because a count that the server cut would hide
// a removal from a gate.
const MaxResources = 100_000

var (
	// ErrTooManyResources reports a deployment with more than MaxResources
	// resources.
	ErrTooManyResources = errors.New("the state holds too many resources to compare")
	// ErrUnreadable reports a deployment whose resources the server cannot
	// count, because a member is ambiguous or has the wrong type. The error
	// names the rule and never a value.
	ErrUnreadable = errors.New("the server cannot read the resources of the state")
)

// StateError reports which of the two states of a write the server could not read.
type StateError struct {
	// Err is the cause.
	Err error
	// Current is true for the state that the write replaces, and false for the
	// new state.
	Current bool
}

// Error implements error.
func (e *StateError) Error() string { return "read " + e.state() + ": " + e.Err.Error() }

// Unwrap returns the cause.
func (e *StateError) Unwrap() error { return e.Err }

// Reason returns the state and the rule that it breaks, for a person. It never
// holds a value of the state: the text of any other cause, for example an error of
// the store, is not in it.
func (e *StateError) Reason() string {
	var reason string

	switch {
	case errors.Is(e.Err, stack.ErrStateBound):
		reason = fmt.Sprintf("it nests deeper than %d levels", stack.MaxStateDepth)
	case errors.Is(e.Err, ErrUnreadable), errors.Is(e.Err, ErrTooManyResources):
		reason = e.Err.Error()
	default:
		reason = "the server cannot get its content. Try again. If the error stays, " +
			"an operator must put the stored file back from a backup"
	}

	return e.state() + ": " + reason
}

func (e *StateError) state() string {
	if e.Current {
		return "the current state"
	}

	return "the new state"
}

// States reads the stored states of a stack. *stack.Updates implements it.
type States interface {
	// CheckImport returns the error with which an import refuses in.
	CheckImport(in stack.CheckpointInput) error
	// StoredState returns the checkpoint of version of ref, or the last saved
	// one for the version 0. It returns stack.ErrNoState when there is none.
	StoredState(ctx context.Context, ref stack.Ref, version int64, reserve func(int64) error) (stack.Checkpoint, error)
}

// Change is what an import or a restore changes in the state of a stack.
type Change struct {
	// Current names the state that the write replaces, or is empty for a
	// stack with no state.
	Current stack.StateDigest
	// Source is the checkpoint that a restore copies, with no deployment. It is
	// the zero value for an import.
	Source stack.Checkpoint
	// Resources is the count of the resources in the new state.
	Resources int64
	// Removed holds each URN of which the new state holds fewer resources than
	// the current state, sorted. A resource that waits for its delete or for
	// its replacement does not count as a live resource. So a URN that keeps
	// only such a resource is removed.
	Removed []string
}

// Reader reads the changes of one stack. Reserve reserves memory for one stored
// state before the read of it. An error of Reserve stops the read.
type Reader struct {
	States  States
	Ref     stack.Ref
	Reserve func(n int64) error
}

// Import reads the change that an import of in makes.
//
// It checks in first, as the import does, and fails with the same errors. It
// fails closed: a deployment that nests deeper than stack.MaxStateDepth fails
// with stack.ErrStateBound, one with more than MaxResources resources fails with
// ErrTooManyResources, and one whose resources the server cannot count fails
// with ErrUnreadable. A failure gives no partial change.
func (r Reader) Import(ctx context.Context, in stack.CheckpointInput) (Change, error) {
	if err := r.States.CheckImport(in); err != nil {
		return Change{}, fmt.Errorf("read the change of an import: %w", err)
	}

	return r.change(ctx, in.Deployment)
}

// Restore reads the change that a restore of version makes, with the rules of
// Import. A version with no checkpoint fails with stack.ErrNoState.
func (r Reader) Restore(ctx context.Context, version int64) (Change, error) {
	// The version 0 is the last saved state for StoredState and no version of a
	// stack, so a restore never names it.
	if version <= 0 {
		return Change{}, fmt.Errorf("read the change of a restore of version %d: %w", version, stack.ErrNoState)
	}

	source, err := r.States.StoredState(ctx, r.Ref, version, r.Reserve)
	if err != nil {
		return Change{}, fmt.Errorf(
			"read the change of a restore of version %d: %w", version, &StateError{Current: false, Err: err},
		)
	}

	change, err := r.change(ctx, source.Deployment)
	if err != nil {
		return Change{}, err
	}

	// The write reads the state again, so the change does not hold its bytes.
	source.Deployment = nil
	change.Source = source

	return change, nil
}

// change compares the deployment next with the current state.
//
// It reads the last saved checkpoint and never a running journal. While another
// update runs, the write of the change does not start. When that update ends in
// between, the current state is another one, and the write that expects Current
// is refused.
func (r Reader) change(ctx context.Context, next []byte) (Change, error) {
	after, err := readResourceSet(ctx, next)
	if err != nil {
		return Change{}, &StateError{Current: false, Err: err}
	}

	var change Change

	change.Resources, change.Removed = after.count, []string{}

	cp, err := r.States.StoredState(ctx, r.Ref, 0, r.Reserve)
	if errors.Is(err, stack.ErrNoState) {
		return change, nil
	}

	if err != nil {
		return Change{}, &StateError{Current: true, Err: err}
	}

	before, err := readResourceSet(ctx, cp.Deployment)
	if err != nil {
		return Change{}, &StateError{Current: true, Err: err}
	}

	change.Current = stack.StateDigestOf(cp.Digest)
	change.Removed = before.removedIn(after)

	// A gate gets no address with a hidden character, so the write is refused here,
	// with the state that holds it.
	if slices.ContainsFunc(change.Removed, hasHidden) {
		return Change{}, &StateError{
			Current: true, Err: unreadable("the write removes a resource whose urn holds a hidden character"),
		}
	}

	return change, nil
}

// hasHidden reports whether urn holds a character that the facts of a gate do not
// accept: a hidden character, or the mark of text that is not valid UTF-8.
func hasHidden(urn string) bool {
	return ident.HasHidden(urn) || strings.ContainsRune(urn, unicode.ReplacementChar)
}

// resourceSet counts the resources of one deployment: all entries, and for each
// URN the live entries and all entries.
type resourceSet struct {
	count int64
	byURN map[string]urnCount
}

// urnCount is the count of the entries of one URN. An entry that waits for its
// delete or its replacement is in all and not in live.
type urnCount struct {
	live int
	all  int
}

// removedIn returns the URNs of which next holds fewer live entries, or fewer
// entries, than b, sorted.
func (b resourceSet) removedIn(next resourceSet) []string {
	removed := []string{}

	for urn, had := range b.byURN {
		if has := next.byURN[urn]; has.live < had.live || has.all < had.all {
			removed = append(removed, urn)
		}
	}

	slices.Sort(removed)

	return removed
}

// The members of a resource that the count reads: its URN, and the marks of a
// resource that is gone or going: the old resource
// of a replacement that waits for its delete, and a resource whose replacement
// did not run yet.
const (
	urnMember                = "urn"
	deleteMember             = "delete"
	pendingReplacementMember = "pendingReplacement"
)

// readResourceSet counts the resources of deployment. It streams the document,
// builds no tree and keeps no value but the URNs. It stops when ctx ends.
//
// The CLI matches a member name in any case and takes the last of a repeated
// member. A reader that takes another one counts other resources than the CLI
// uses. So the read refuses a repeated member that it needs, with
// ErrUnreadable. The CLI never writes one.
func readResourceSet(ctx context.Context, deployment []byte) (resourceSet, error) {
	r := resourceReader{
		// The decoder reads a bytes.Buffer in place, so the scan does not copy
		// the deployment, also not for one large value.
		dec:   jsontext.NewDecoder(bytes.NewBuffer(deployment), jsontext.AllowDuplicateNames(true)),
		ended: ctx.Err,
		set:   resourceSet{count: 0, byURN: map[string]urnCount{}},
	}

	seen := false

	err := r.members(func(name string) error {
		if !strings.EqualFold(name, "resources") {
			return r.skip()
		}

		if seen {
			return unreadable("the member resources is there more than once")
		}

		seen = true

		return r.resources()
	})
	if err != nil {
		return resourceSet{}, err
	}

	if _, err := r.dec.ReadToken(); !errors.Is(err, io.EOF) {
		return resourceSet{}, unreadable("data follows the JSON object")
	}

	return r.set, nil
}

// resourceReader reads the resources of one deployment from dec into set.
type resourceReader struct {
	dec *jsontext.Decoder
	// ended returns the error of a read that must stop.
	ended func() error
	set   resourceSet
}

// members reads one object and calls each with the name of each member, before
// its value. each reads the value.
func (r *resourceReader) members(each func(name string) error) error {
	if r.dec.PeekKind() != jsontext.KindBeginObject {
		return r.fault("a value is not a JSON object")
	}

	if _, err := r.token(); err != nil {
		return err
	}

	for {
		tok, err := r.token()
		if err != nil {
			return err
		}

		if tok.Kind() == jsontext.KindEndObject {
			return nil
		}

		if err := each(tok.String()); err != nil {
			return err
		}
	}
}

// resources reads the value of the member resources. A null value holds no
// resource, as for the CLI.
func (r *resourceReader) resources() error {
	kind := r.dec.PeekKind()
	if kind == jsontext.KindNull {
		return r.skip()
	}

	if kind != jsontext.KindBeginArray {
		return r.fault("the member resources is not an array")
	}

	if _, err := r.token(); err != nil {
		return err
	}

	for r.dec.PeekKind() != jsontext.KindEndArray {
		if err := r.resource(); err != nil {
			return err
		}
	}

	_, err := r.token()

	return err
}

// resource reads one entry of the resources and counts it.
func (r *resourceReader) resource() error {
	urn := ""
	flags := map[string]bool{}
	seen := map[string]bool{}

	err := r.members(func(name string) error {
		known := resourceMember(name)
		if known == "" {
			return r.skip()
		}

		if seen[known] {
			return unreadable("a resource holds the member " + known + " more than once")
		}

		seen[known] = true

		if known == urnMember {
			tok, err := r.scalar(jsontext.KindString)
			urn = tok

			return err
		}

		set, err := r.flag()
		flags[known] = set

		return err
	})
	if err != nil {
		return err
	}

	if urn == "" {
		return unreadable("a resource has no urn")
	}

	r.set.count++
	if r.set.count > MaxResources {
		return fmt.Errorf("%w: more than %d", ErrTooManyResources, MaxResources)
	}

	c := r.set.byURN[urn]
	c.all++

	if !flags[deleteMember] && !flags[pendingReplacementMember] {
		c.live++
	}

	r.set.byURN[urn] = c

	return nil
}

// resourceMember returns the known name that name matches in any case, or an
// empty text for a member that the count does not need.
func resourceMember(name string) string {
	for _, known := range []string{urnMember, deleteMember, pendingReplacementMember} {
		if strings.EqualFold(name, known) {
			return known
		}
	}

	return ""
}

// flag reads a boolean. A null value is false, as for the CLI.
func (r *resourceReader) flag() (bool, error) {
	kind := r.dec.PeekKind()
	if kind != jsontext.KindTrue && kind != jsontext.KindFalse && kind != jsontext.KindNull {
		return false, r.fault("a mark of a resource is not a boolean")
	}

	tok, err := r.token()

	return tok.Kind() == jsontext.KindTrue, err
}

// scalar reads one value of the kind want and returns its text.
func (r *resourceReader) scalar(want jsontext.Kind) (string, error) {
	if r.dec.PeekKind() != want {
		return "", r.fault("the urn of a resource is not a string")
	}

	tok, err := r.token()
	if err != nil {
		return "", err
	}

	return tok.String(), nil
}

// skip reads one value that the count does not need.
func (r *resourceReader) skip() error {
	depth := r.dec.StackDepth()

	for {
		if _, err := r.token(); err != nil {
			return err
		}

		if r.dec.StackDepth() <= depth {
			return nil
		}
	}
}

// token reads the next token. A value or a member name below stack.MaxStateDepth
// levels fails with stack.ErrStateBound.
func (r *resourceReader) token() (jsontext.Token, error) {
	var none jsontext.Token

	kind := r.dec.PeekKind()
	ends := kind == jsontext.KindEndObject || kind == jsontext.KindEndArray

	if !ends && r.dec.StackDepth() > stack.MaxStateDepth {
		return none, fmt.Errorf("%w: more than %d levels", stack.ErrStateBound, stack.MaxStateDepth)
	}

	// A read that stops because its context ended is not an unreadable state.
	if err := r.ended(); err != nil {
		return none, fmt.Errorf("read the resources: %w", err)
	}

	tok, err := r.dec.ReadToken()
	if err != nil {
		return none, unreadable("it is not valid JSON")
	}

	return tok, nil
}

// fault returns the error of a value with a kind that the read does not
// accept: the error of the decoder when it has one, else reason.
func (r *resourceReader) fault(reason string) error {
	if r.dec.PeekKind() == jsontext.KindInvalid {
		if _, err := r.token(); err != nil {
			return err
		}
	}

	return unreadable(reason)
}

// unreadable returns ErrUnreadable with the rule that the deployment
// breaks. The text never holds a value of the deployment.
func unreadable(reason string) error {
	return fmt.Errorf("%w: %s", ErrUnreadable, reason)
}
