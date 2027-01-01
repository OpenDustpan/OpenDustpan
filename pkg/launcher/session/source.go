package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// SourceFailedError is the refusal of a job whose code never comes. Its text has only
// the status and the code of the answer, as the text of each other refusal, so a log can
// hold it.
type SourceFailedError struct {
	refusal error
	reason  string
}

// Error implements error.
func (e *SourceFailedError) Error() string { return e.refusal.Error() }

// Unwrap returns the refusal.
func (e *SourceFailedError) Unwrap() error { return e.refusal }

// Format implements fmt.Formatter, so that no verb writes the reason.
func (e *SourceFailedError) Format(f fmt.State, verb rune) {
	text := e.Error()
	if verb == 'q' {
		text = strconv.Quote(text)
	}

	if _, err := io.WriteString(f, text); err != nil {
		// The package fmt keeps the error of the writer.
		return
	}
}

// Reason returns why the server has no code, in the words of the server. Do not write it
// to a log. It is for the report of the phase, which goes back to the same server.
func (e *SourceFailedError) Reason() string { return e.reason }

// sourceRefusal returns err, the refusal in resp, with the reason of a failed source.
func sourceRefusal(resp *Response, err error) error {
	var body protocol.Error

	answer, ok := errors.AsType[*Error](err)
	if !ok || answer.Code != protocol.ErrorSourceFailed || json.Unmarshal(resp.Body, &body) != nil ||
		body.Message == "" {
		return err
	}

	return &SourceFailedError{refusal: err, reason: body.Message}
}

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
	// complete answer or when w failed. The error text of a call shows the text of a
	// SafeError only. The end of ctx is its only time limit.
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
// that wraps ErrSourceNotReady while the server gets the code, a SourceFailedError
// when the code never comes, ErrInvalid when
// the pack has more than limit bytes or the transport cannot stream, ErrWrite when w
// failed, and the
// errors of the other calls. After an error, w can have a part of the pack.
func (s *Session) GetSource(ctx context.Context, w io.Writer, limit int64) (Source, error) {
	got, err := s.download(ctx, protocol.PathSessionSource, w, limit)
	if err != nil {
		return Source{}, err
	}

	return Source{
		Commit: got.Header(protocol.HeaderCommit), PackSHA256: got.Header(protocol.HeaderPackSHA256),
		Size: got.Written,
	}, nil
}

// GetFileSetManifest writes the manifest of the file set of the job to w and returns its
// size. Nothing checked its content yet. It returns ErrInvalid when the manifest has more
// than limit bytes or the transport cannot stream, ErrWrite when w failed, and the errors
// of the other calls. After an error, w can have a part of the manifest.
func (s *Session) GetFileSetManifest(ctx context.Context, w io.Writer, limit int64) (int64, error) {
	return s.downloadFiles(ctx, protocol.PathSessionFilesManifest, w, limit)
}

// GetFileSetTar is GetFileSetManifest for the tar file of the file set.
func (s *Session) GetFileSetTar(ctx context.Context, w io.Writer, limit int64) (int64, error) {
	return s.downloadFiles(ctx, protocol.PathSessionFilesTar, w, limit)
}

// downloadFiles writes one part of the file set of the job to w and returns its size.
func (s *Session) downloadFiles(ctx context.Context, path string, w io.Writer, limit int64) (int64, error) {
	got, err := s.download(ctx, path, w, limit)
	if err != nil {
		return 0, err
	}

	return got.Written, nil
}

// download streams the answer of the session route path to w.
func (s *Session) download(ctx context.Context, path string, w io.Writer, limit int64) (*Download, error) {
	down, ok := s.client.Transport.(Downloader)
	if !ok {
		return nil, fmt.Errorf("%w: the transport cannot stream a source", ErrInvalid)
	}

	req := &Request{Method: methodGet, Path: path, Body: nil, Header: nil, NewConn: false}

	header, err := s.client.signedHeader(s.key, s.ID, req, nil)
	if err != nil {
		return nil, err
	}

	req.Header = header

	sink := &sinkWriter{w: w, err: nil}

	got, err := down.Download(ctx, s.client.released(req), sink, limit)
	if sink.err != nil {
		return nil, fmt.Errorf("%w: %w", ErrWrite, sink.err)
	}

	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %w", ErrUnavailable, req.Method, req.Path, failedCall(err))
	}

	if err = check(&got.Response, statusOK); err != nil {
		return nil, fmt.Errorf("get the source: %w", sourceRefusal(&got.Response, err))
	}

	if got.Written > limit {
		return nil, fmt.Errorf("%w: the source has more than %d bytes", ErrInvalid, limit)
	}

	return got, nil
}
