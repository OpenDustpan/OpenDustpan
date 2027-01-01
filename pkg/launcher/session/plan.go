package session

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ErrPlanStale reports a plan that the server did not store, because the state
// changed after the plan phase read it. The server has failed the phase.
var ErrPlanStale = errors.New("the state changed after the plan read it")

// StreamRequest is a request whose body or answer does not stay in memory.
type StreamRequest struct {
	// Request holds the method, the path and the header. Its Body is not sent.
	Request Request
	// Body is the body of the request, with Size bytes, or nil for none.
	Body io.Reader
	Size int64
	// Sink gets the body of an answer with the status 200, or nil: then the
	// answer holds its body. The transport writes at most SinkMax bytes and
	// fails for a longer body. After an error, the sink can hold a part of the
	// body.
	Sink    io.Writer
	SinkMax int64
}

// StreamTransport is a Transport that also streams a plan part. It returns an
// error when it got no answer, or no complete answer. The error text of a call
// shows the text of a SafeError only.
type StreamTransport interface {
	Transport
	Stream(ctx context.Context, req *StreamRequest) (*Response, error)
}

// stream sends a signed request of the session through the StreamTransport of
// the client. A client with another transport sends nothing and fails.
func (s *Session) stream(ctx context.Context, req *StreamRequest, contentSHA256 []byte) (*Response, error) {
	tr, ok := s.client.Transport.(StreamTransport)
	if !ok {
		return nil, fmt.Errorf("%w: the transport streams no plan part", ErrInvalid)
	}

	header, err := s.client.signedHeader(s.key, s.ID, &req.Request, contentSHA256)
	if err != nil {
		return nil, err
	}

	header[protocol.HeaderRelease] = s.client.Release

	out := *req
	out.Request = Request{
		Method: req.Request.Method, Path: req.Request.Path, Body: nil, Header: header, NewConn: false,
	}

	resp, err := tr.Stream(ctx, &out)
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %w", ErrUnavailable, out.Request.Method, out.Request.Path, failedCall(err))
	}

	return resp, nil
}

// planPath returns the path of a plan route with the part filled in. It
// refuses a kind that is not a part of a plan.
//
// Defense in depth: the caller and the server check the kind too; this check
// stays so that a hostile kind in an assignment never reaches a path.
func planPath(pattern, kind string) (string, error) {
	if kind != string(job.OutputPlanDisplay) && kind != string(job.OutputPlanApply) {
		return "", fmt.Errorf("%w: the output is not a part of a plan", ErrInvalid)
	}

	return strings.Replace(pattern, "{part}", kind, 1), nil
}

// PutPlanPart uploads the part p of the plan of a plan phase from body. The
// proof signs the hash of p, and the server refuses a body with another hash.
func (s *Session) PutPlanPart(ctx context.Context, p protocol.PlanPart, body io.Reader) error {
	path, err := planPath(protocol.PathSessionPlanUpload, p.Kind)
	if err != nil {
		return err
	}

	sum, err := hex.DecodeString(p.SHA256)
	if err != nil || !job.ValidHash(p.SHA256) {
		return fmt.Errorf("%w: the hash of the plan part is not valid", ErrInvalid)
	}

	resp, err := s.stream(ctx, &StreamRequest{
		Request: Request{
			Method: methodPut, Path: path, Body: nil,
			Header: map[string]string{headerContentType: contentBytes}, NewConn: false,
		},
		Body: body, Size: p.Size, Sink: nil, SinkMax: 0,
	}, sum)
	if err != nil {
		return err
	}

	return planAnswer("upload the plan part "+p.Kind, resp, statusNoContent)
}

// CommitPlan stores the uploaded parts as the plan of the phase. It returns
// ErrPlanStale when the state changed after the phase read it.
func (s *Session) CommitPlan(ctx context.Context, parts []protocol.PlanPart) error {
	resp, err := s.Post(ctx, protocol.PathSessionPlanCommit, protocol.PlanCommit{Parts: parts})
	if err != nil {
		return err
	}

	return planAnswer("commit the plan", resp, statusNoContent)
}

// GetPlanPart writes the part kind of the plan of an apply phase to w. It fails
// for a part above maxSize bytes. The caller checks the size and the hash. After
// an error, w can hold a part of the content.
func (s *Session) GetPlanPart(ctx context.Context, kind string, maxSize int64, w io.Writer) error {
	path, err := planPath(protocol.PathSessionPlanPart, kind)
	if err != nil {
		return err
	}

	resp, err := s.stream(ctx, &StreamRequest{
		Request: Request{Method: methodGet, Path: path, Body: nil, Header: nil, NewConn: false},
		Body:    nil, Size: 0, Sink: w, SinkMax: maxSize,
	}, nil)
	if err != nil {
		return err
	}

	return planAnswer("read the plan part "+kind, resp, statusOK)
}

// PutUnstoredState uploads the recovery file errored.tfstate of a changing
// step from body. The proof signs the hash of the file, and the server refuses
// a body with another hash. A successful upload answers 204.
func (s *Session) PutUnstoredState(
	ctx context.Context, step string, size int64, sha256Hex string, body io.Reader,
) error {
	if err := checkStep(step); err != nil {
		return err
	}

	if size < 0 || size > job.MaxUnstoredStateBytes {
		return fmt.Errorf("%w: the recovery file has %d bytes", ErrInvalid, size)
	}

	if !job.ValidUnstoredSHA256(sha256Hex) {
		return fmt.Errorf("%w: the hash of the recovery file is not valid", ErrInvalid)
	}

	sum, err := hex.DecodeString(sha256Hex)
	if err != nil {
		return fmt.Errorf("%w: the hash of the recovery file is not valid", ErrInvalid)
	}

	resp, err := s.stream(ctx, &StreamRequest{
		Request: Request{
			Method: methodPut, Path: StepPath(protocol.PathSessionUnstoredState, step, 0), Body: nil,
			Header: map[string]string{headerContentType: contentBytes}, NewConn: false,
		},
		Body: body, Size: size, Sink: nil, SinkMax: 0,
	}, sum)
	if err != nil {
		return err
	}

	return planAnswer("upload the recovery file of step "+step, resp, statusNoContent)
}

// planAnswer checks the answer to a call of a plan.
func planAnswer(what string, resp *Response, want int) error {
	err := check(resp, want)
	if err == nil {
		return nil
	}

	var answer *Error
	if errors.As(err, &answer) && answer.Code == protocol.ErrorPlanStale {
		return fmt.Errorf("%s: %w: %w", what, ErrPlanStale, err)
	}

	return fmt.Errorf("%s: %w", what, err)
}
