package provider

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/profile"
)

// Rotate calls the rotator name for one rotation. It checks the request with
// CheckRotateRequest before the call, gives the rotator a deep copy of the
// request, stops waiting at MaxTimeout or at the end of ctx, and checks the
// result with CheckRotation. Each error wraps one class of the provider
// errors, or ErrAdapter, and its message holds no secret of the request or
// of the result. On an error the Rotation is zero.
//
// The server calls it only while it holds the rotation lease of the block.
func (r *Registry) Rotate(ctx context.Context, name string, req RotateRequest) (Rotation, error) {
	e, err := r.rotator(name)
	if err != nil {
		return Rotation{}, err
	}

	secrets := requestSecrets(req.Inputs, req.State, req.Login, req.Credential)

	// Defense in depth: each rotator also checks its request. This check
	// stays so that a rotator that skips it never gets a malformed request.
	if checkErr := CheckRotateRequest(&e.spec, &req); checkErr != nil {
		return Rotation{}, rotatorError(checkErr, secrets)
	}

	ctx, cancel := context.WithTimeout(ctx, MaxTimeout)
	defer cancel()

	rot, err := callRotator(ctx, func(ctx context.Context) (Rotation, error) {
		return e.r.Rotate(ctx, cloneRotateRequest(req))
	})
	if err != nil {
		return Rotation{}, rotatorError(err, secrets)
	}

	// Defense in depth: the conformance suite checks each rotator for these
	// rules too. This check stays so that a rotator with a fault cannot give
	// the server a credential that breaks its spec.
	if checkErr := CheckRotation(&e.spec, &req, &rot); checkErr != nil {
		secrets = append(secrets, secretsOf(rot.Credential)...)
		secrets = append(secrets, secretsOf(rot.State)...)

		return Rotation{}, rotatorError(checkErr, secrets)
	}

	rot.Credential, rot.State = cloneValue(rot.Credential), cloneValue(rot.State)

	return rot, nil
}

// Retire calls the rotator name to revoke the credential of an earlier
// rotation, with the checks and the limits of Rotate.
func (r *Registry) Retire(ctx context.Context, name string, req RetireRequest) error {
	e, err := r.rotator(name)
	if err != nil {
		return err
	}

	secrets := requestSecrets(req.Inputs, req.State, req.Login, req.Credential)

	// Defense in depth: each rotator also checks its request. This check
	// stays so that a rotator that skips it never gets a malformed request.
	if checkErr := CheckRetireRequest(&e.spec, &req); checkErr != nil {
		return rotatorError(checkErr, secrets)
	}

	ctx, cancel := context.WithTimeout(ctx, MaxTimeout)
	defer cancel()

	_, err = callRotator(ctx, func(ctx context.Context) (Rotation, error) {
		return Rotation{}, e.r.Retire(ctx, RetireRequest{
			RotationID: req.RotationID, Inputs: cloneValue(req.Inputs), State: cloneValue(req.State),
			Login: cloneLogin(req.Login), Credential: cloneValue(req.Credential), Slot: req.Slot,
		})
	})
	if err != nil {
		return rotatorError(err, secrets)
	}

	return nil
}

func (r *Registry) rotator(name string) (rotatorEntry, error) {
	if checkName(name) != nil {
		return rotatorEntry{}, fmt.Errorf("%w: %w: a rotator name is not valid", profile.ErrInvalid,
			ErrUnknownProvider)
	}

	e, found := r.rotators[name]
	if !found {
		return rotatorEntry{}, fmt.Errorf("%w: %w: no rotator %s", profile.ErrInvalid, ErrUnknownProvider, name)
	}

	return e, nil
}

// callRotator runs call in its own goroutine and returns when call returns
// or ctx ends, whichever is first, as callOpen does for a provider. A panic
// of the rotator is an ErrAdapter with no text of the panic.
func callRotator(ctx context.Context, call func(context.Context) (Rotation, error)) (Rotation, error) {
	type answer struct {
		err error
		rot Rotation
	}

	done := make(chan answer, 1)

	go func() {
		defer func() {
			if v := recover(); v != nil {
				done <- answer{
					err: fmt.Errorf("%w: the rotator stopped with a panic", ErrAdapter),
					rot: Rotation{Credential: nil, State: nil, Identity: ""},
				}
			}
		}()

		rot, err := call(ctx)
		done <- answer{err: err, rot: rot}
	}()

	select {
	case a := <-done:
		return a.rot, a.err
	case <-ctx.Done():
		return Rotation{}, fmt.Errorf("%w: the rotator did not end before its deadline", ErrUnavailable)
	}
}

// rotatorError keeps the class of err, or ErrAdapter for an error of no
// class, and cleans its message.
func rotatorError(err error, secrets []string) error {
	class := ErrAdapter

	for _, c := range classes() {
		if errors.Is(err, c) {
			class = c

			break
		}
	}

	return &RotatorError{Err: class, Message: CleanMessage(err.Error(), secrets)}
}

// RotatorError is the error of Rotate and Retire of a Registry. Err is the
// class: profile.ErrInvalid, profile.ErrMissingDependency, ErrRemoteDenied,
// ErrRemoteNotFound, ErrUnavailable, ErrTooLarge or ErrAdapter. Message holds
// no secret and has at most MaxErrorBytes.
type RotatorError struct {
	Err     error
	Message string
}

// Error implements error.
func (e *RotatorError) Error() string { return "rotator: " + e.Message }

// Unwrap returns the class of the error.
func (e *RotatorError) Unwrap() error { return e.Err }

func requestSecrets(in, state Value, login *Result, credential Value) []string {
	out := append(secretsOf(in), secretsOf(state)...)
	out = append(out, secretsOf(credential)...)

	if login != nil {
		out = append(out, secretsOf(login.Value)...)
	}

	return out
}

func cloneRotateRequest(r RotateRequest) RotateRequest {
	return RotateRequest{
		RotationID: r.RotationID, Inputs: cloneValue(r.Inputs), State: cloneValue(r.State),
		Login: cloneLogin(r.Login), Credential: cloneValue(r.Credential), Slot: r.Slot,
	}
}

func cloneLogin(l *Result) *Result {
	if l == nil {
		return nil
	}

	c := cloneResult(*l)

	return &c
}
