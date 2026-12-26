package session

import (
	"context"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Download is the answer to a streamed read.
type Download struct {
	// Response is the answer. Its Body is empty for the status 200.
	Response Response
	// Header returns the value of a header of the answer, or "".
	Header func(name string) string
	// Written is the number of bytes that went to the writer.
	Written int64
}

// Downloader is a Transport that can stream the body of an answer. The
// launcher needs it for the source of a job, which does not fit in memory.
type Downloader interface {
	// Download sends req and writes the body of an answer 200 to w. It writes
	// at most limit bytes, and one byte more only to report that the body is
	// longer: Written is then limit+1. It returns an error when it got no
	// complete answer or when w failed. The end of ctx is its only time limit.
	Download(ctx context.Context, req *Request, w io.Writer, limit int64) (*Download, error)
}

// Source is the pack that the server sent for the job of a session. Nothing
// checked its content yet.
type Source struct {
	// Commit and PackSHA256 are the headers of the answer.
	Commit     string
	PackSHA256 string
	// Size is the number of bytes that went to the writer.
	Size int64
}

// sinkWriter keeps the first error of w. A transport reports it like an error of the
// connection, and only the second is worth another call.
type sinkWriter struct {
	w   io.Writer
	err error
}

// Write implements io.Writer.
func (s *sinkWriter) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}

	if err == nil {
		return n, nil
	}

	if s.err == nil {
		s.err = err
	}

	return n, fmt.Errorf("write the source: %w", err)
}

// GetSource writes the pack of the source of the job to w. It returns an error
// that wraps ErrSourceNotReady while the server gets the code, ErrInvalid when
// the pack has more than limit bytes or the transport cannot stream, ErrWrite when w
// failed, and the
// errors of the other calls. After an error, w can have a part of the pack.
func (s *Session) GetSource(ctx context.Context, w io.Writer, limit int64) (Source, error) {
	var none Source

	down, ok := s.client.Transport.(Downloader)
	if !ok {
		return none, fmt.Errorf("%w: the transport cannot stream a source", ErrInvalid)
	}

	req := &Request{Method: methodGet, Path: protocol.PathSessionSource, Body: nil, Header: nil}

	header, err := s.client.signedHeader(s.key, s.ID, req, nil)
	if err != nil {
		return none, err
	}

	req.Header = header

	sink := &sinkWriter{w: w, err: nil}

	got, err := down.Download(ctx, s.client.released(req), sink, limit)
	if sink.err != nil {
		return none, fmt.Errorf("%w: %w", ErrWrite, sink.err)
	}

	if err != nil {
		return none, fmt.Errorf("%w: get the source: %w", ErrUnavailable, err)
	}

	if err = check(&got.Response, statusOK); err != nil {
		return none, fmt.Errorf("get the source: %w", err)
	}

	if got.Written > limit {
		return none, fmt.Errorf("%w: the source has more than %d bytes", ErrInvalid, limit)
	}

	return Source{
		Commit: got.Header(protocol.HeaderCommit), PackSHA256: got.Header(protocol.HeaderPackSHA256),
		Size: got.Written,
	}, nil
}
