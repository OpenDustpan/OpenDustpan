package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ErrPlanPart reports an answer whose content is not the plan part that the
// assignment names: another size or another SHA-256.
var ErrPlanPart = errors.New("the content is not the plan part of the assignment")

// CheckPlanKind returns ErrInvalid for a kind that is not one of the two plan
// outputs. The error never holds the kind.
//
// Defense in depth: the caller checks the kinds of the assignment, and the
// server checks the kind of the path; this check stays so that a hostile kind
// never changes the path of a call.
func CheckPlanKind(kind string) error {
	if kind != string(job.OutputPlanDisplay) && kind != string(job.OutputPlanApply) {
		return fmt.Errorf("%w: a plan part is %s or %s", ErrInvalid, job.OutputPlanDisplay, job.OutputPlanApply)
	}

	return nil
}

// PutPlanPart stages content as the part kind of the plan of a plan phase. It
// returns the part for CommitPlan, with the size and the hash of the bytes
// that it sent. A second call with the same content before the commit changes
// nothing. It returns ErrInvalid, before a call, for an unknown kind and for
// content above job.MaxPlanPart bytes.
func (s *Session) PutPlanPart(ctx context.Context, kind string, content []byte) (protocol.PlanPart, error) {
	if err := CheckPlanKind(kind); err != nil {
		return protocol.PlanPart{}, err
	}

	if len(content) > job.MaxPlanPart {
		return protocol.PlanPart{}, fmt.Errorf("%w: a plan part has at most %d bytes", ErrInvalid, job.MaxPlanPart)
	}

	sum := sha256.Sum256(content)

	resp, err := s.signedPut(ctx, planPath(protocol.PathSessionPlanUpload, kind), content, sum[:])
	if err != nil {
		return protocol.PlanPart{}, err
	}

	if err = check(resp, statusNoContent); err != nil {
		return protocol.PlanPart{}, fmt.Errorf("upload plan part %s: %w", kind, err)
	}

	return protocol.PlanPart{
		Kind: kind, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:]), Path: "",
	}, nil
}

// CommitPlan stores the staged parts as the plan of the phase. A second call
// with the same parts changes nothing. It returns ErrPlanStale when the plan
// read an old state version: the server then failed the phase.
func (s *Session) CommitPlan(ctx context.Context, parts []protocol.PlanPart) error {
	return s.noContent(ctx, "commit the plan", protocol.PathSessionPlanCommit, protocol.PlanCommit{Parts: parts})
}

// PlanPart reads one part of the plan that the apply phase applies. want is
// the part of the assignment. It returns content only when its size and its
// SHA-256 are those of want, and ErrPlanPart for other content. It returns
// ErrInvalid, before a call, for a kind, a size or a hash that is not valid,
// and ErrPlanStale when the stored plan is gone or not valid.
func (s *Session) PlanPart(ctx context.Context, want protocol.PlanPart) ([]byte, error) {
	if err := CheckPlanKind(want.Kind); err != nil {
		return nil, err
	}

	// Defense in depth: the caller checks the parts of the assignment; this
	// check stays so that a size that is not valid never raises the limit of
	// the answer.
	if want.Size < 0 || want.Size > job.MaxPlanPart || !job.ValidHash(want.SHA256) {
		return nil, fmt.Errorf("%w: the size or the hash of the plan part is not valid", ErrInvalid)
	}

	// An answer with an error needs room for its body too.
	resp, err := s.signedGet(ctx, planPath(protocol.PathSessionPlanPart, want.Kind), max(want.Size, protocol.MaxBody))
	if err != nil {
		return nil, err
	}

	if err = check(resp, statusOK); err != nil {
		return nil, fmt.Errorf("read plan part %s: %w", want.Kind, err)
	}

	if int64(len(resp.Body)) != want.Size {
		return nil, fmt.Errorf("%w: part %s has %d bytes, want %d", ErrPlanPart, want.Kind, len(resp.Body), want.Size)
	}

	if sum := sha256.Sum256(resp.Body); hex.EncodeToString(sum[:]) != want.SHA256 {
		return nil, fmt.Errorf("%w: part %s has another SHA-256", ErrPlanPart, want.Kind)
	}

	return resp.Body, nil
}

// planPath returns the path of a plan route for the part kind.
func planPath(pattern, kind string) string {
	return strings.Replace(pattern, "{part}", kind, 1)
}
