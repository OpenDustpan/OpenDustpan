package tfe

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// errNoOutputChecker reports a handler without the output sharing checker. The
// routes that answer outputs fail closed with it: they answer 500 and no
// output.
var errNoOutputChecker = errors.New("no output sharing checker is configured")

// clientEncryptedDetail is the detail of the 409 that a read of outputs only
// gets for a state that the client encrypted. It names the reason and no
// object.
const clientEncryptedDetail = "the client encrypted the state of the workspace, " +
	"so the server cannot answer its outputs only; read the state with unit:read"

// outputRead is one read of the outputs of a workspace.
type outputRead struct {
	obj identity.Object
	// workspace is the stable ID of the workspace whose outputs are read.
	workspace workspace.ID
	// version is the state version that the route answers.
	version workspace.StateVersionID
	// loaded names the outputs that the route loaded and wants to answer.
	loaded []outputshare.OutputName
	// secrets is true when the answer holds a secret output.
	secrets bool
	// single is true when the route answers one output by its name.
	single bool
	// otherUnit is true for a job that reads another unit. authorizeOutputRead
	// sets it.
	otherUnit bool
}

// authorizeOutputRead decides a read of outputs of the state version
// read.version of a workspace. The route table already needed
// unit:read-outputs on the unit. This call adds the checks that the route
// table cannot make:
//   - A read of the current state version by a principal goes through the
//     output sharing checker: the grant, the secret output, the latest state
//     and the state that the client encrypted.
//   - A read of an older state version needs unit:read, and unit:read-secrets
//     for a secret output. Old outputs can hold rotated values, so unit:read-outputs
//     does not reach them. A job of another unit never gets one.
//   - A job reading another unit in its own namespace needs the naming rule
//     and starter grants. The job cannot read a shared secret value. The
//     decision says which of the loaded outputs the answer may hold.
//
// Defense in depth: the route table checks unit:read-outputs too. This stays
// so that a route that skips its row cannot answer outputs.
func (h *Handler) authorizeOutputRead(
	ctx context.Context, r *http.Request, p identity.Principal, read outputRead,
) (outputshare.Decision, error) {
	var none outputshare.Decision

	current, err := h.workspaces.Current(ctx, read.workspace)

	isCurrent := err == nil && current.ID == read.version
	if err != nil && !errors.Is(err, workspace.ErrNoState) {
		return none, fmt.Errorf("read the current state of %s: %w", read.obj, err)
	}

	shared, err := h.sharedJobRead(ctx, p, read.obj.WithUnitID(read.workspace.String()))
	if err != nil {
		return none, err
	}
	// A job of another unit always goes to the checker, also for a state version
	// that is not the latest one. The checker denies that version.
	// Defense in depth: the authorizer refuses unit:read to a job of another
	// unit too. This order stays so that a grant of unit:read alone cannot give
	// such a job the outputs with no sharing rule.
	if !shared && (!isCurrent || p.JobTokenID() != "") {
		if wholeErr := h.authorizeWholeStateRead(ctx, r, p, read); wholeErr != nil {
			return none, wholeErr
		}

		return outputshare.Unfiltered(outputshare.ReadByPrincipal, read.secrets), nil
	}

	read.otherUnit = shared

	return h.checkOutputRead(ctx, r, p, read)
}

// checkOutputRead asks the output sharing checker for a read of the current
// state.
func (h *Handler) checkOutputRead(
	ctx context.Context, r *http.Request, p identity.Principal, read outputRead,
) (outputshare.Decision, error) {
	if h.outputs == nil {
		return outputshare.Decision{}, errNoOutputChecker
	}

	req := outputshare.ReadRequest{
		Caller: p,
		Producer: outputshare.Placement{
			Unit:       read.obj.WithUnitID(read.workspace.String()),
			Collection: identity.Object{},
		},
		Attachment: outputshare.AttachmentRef{Attachment: "", Profile: "", Block: "", Revision: 0},
		Latest:     read.version.String(),
		// The checker denies a job a secret output that a rule names. It gets no
		// Secrets for a job, because a denial of each secret would tell the job
		// which names exist.
		Secrets: read.secrets && !read.otherUnit,
		Loaded:  read.loaded,
		Single:  read.single,
	}

	decision, err := h.outputs.CheckRead(h.guard.WithOutputRead(ctx, r), &req)
	if err != nil {
		return outputshare.Decision{}, fmt.Errorf("check the read of outputs: %w", err)
	}

	// Defense in depth: the checker denies this read too. This check stays so
	// that no decision can release a shared secret value.
	namedSecret := func(o outputshare.OutputName) bool { return o.Secret && decision.Shares(o.Name) }
	if read.otherUnit && read.single && slices.ContainsFunc(read.loaded, namedSecret) {
		return outputshare.Decision{}, identity.ErrDenied
	}

	return decision, nil
}

// outputNames returns the name and the secret mark of each output.
func outputNames(outputs []stateVersionOutputResource) []outputshare.OutputName {
	names := make([]outputshare.OutputName, 0, len(outputs))
	for i := range outputs {
		names = append(names, outputshare.OutputName{
			Name: outputs[i].Attributes.Name, Secret: outputs[i].Attributes.Sensitive,
		})
	}

	return names
}

// jobOutputScope distinguishes the unit of a job from a shared unit.
// A checker without a job path keeps the whole-state requirements.
type jobOutputScope interface {
	SharedJobRead(ctx context.Context, p identity.Principal, u identity.Object) (bool, error)
}

func (h *Handler) sharedJobRead(ctx context.Context, p identity.Principal, u identity.Object) (bool, error) {
	scope, ok := h.outputs.(jobOutputScope)
	if !ok || p.JobTokenID() == "" {
		return false, nil
	}
	shared, err := scope.SharedJobRead(ctx, p, u)
	if err != nil {
		return false, fmt.Errorf("read the job scope: %w", err)
	}
	return shared, nil
}

// authorizeWholeStateRead needs the actions of a read of the whole state:
// unit:read, and unit:read-secrets for a secret output.
func (h *Handler) authorizeWholeStateRead(
	ctx context.Context, r *http.Request, p identity.Principal, read outputRead,
) error {
	actions := []identity.Action{identity.ActionUnitRead}
	if read.secrets {
		actions = append(actions, identity.ActionUnitReadSecrets)
	}

	for _, action := range actions {
		if err := h.guard.Authorize(ctx, r, p, action, read.obj); err != nil {
			return fmt.Errorf("authorize %s: %w", action, err)
		}
	}

	return nil
}

// authorizeVersionRead checks the action of a read of the state version sv
// before the handler looks up an output name. A read of the current state
// version by a principal or a job of another unit passes here, and the output
// sharing checker decides it later. A read of an older state version, or a
// read of the unit of the job, needs unit:read on the unit. Checking the action first
// makes the answer for an older state version the same for a known and an
// unknown output name, so the answer does not reveal which old output names
// exist.
func (h *Handler) authorizeVersionRead(
	ctx context.Context, r *http.Request, p identity.Principal, obj identity.Object, sv workspace.StateVersion,
) error {
	current, err := h.workspaces.Current(ctx, sv.Workspace)
	if err != nil && !errors.Is(err, workspace.ErrNoState) {
		return fmt.Errorf("read the current state of %s: %w", obj, err)
	}

	shared, scopeErr := h.sharedJobRead(ctx, p, obj.WithUnitID(sv.Workspace.String()))
	if scopeErr != nil {
		return scopeErr
	}
	if err == nil && current.ID == sv.ID && (p.JobTokenID() == "" || shared) {
		return nil
	}

	read := outputRead{
		obj: obj, workspace: sv.Workspace, version: sv.ID, loaded: nil, secrets: false, single: false, otherUnit: false,
	}

	return h.authorizeWholeStateRead(ctx, r, p, read)
}
