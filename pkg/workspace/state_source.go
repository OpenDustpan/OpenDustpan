package workspace

import (
	"errors"
	"fmt"
	"io"
)

// errStorageRead reports a read of stored state that the storage ended with an error.
// The opener of sealed content reports such an error as damaged content, so without
// this mark nobody can tell a storage that does not answer from a damaged state.
var errStorageRead = errors.New("the storage did not give the complete content")

// sealedStateReader reads the sealed bytes of the storage and remembers whether the storage
// failed. The end of the content is not a failure.
type sealedStateReader struct {
	r      io.Reader
	failed bool
}

// Read implements io.Reader.
func (s *sealedStateReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)

	return n, s.note(err)
}

// note remembers a failure of the storage and returns err unchanged, so that the caller
// sees io.EOF.
func (s *sealedStateReader) note(err error) error {
	if err != nil && !errors.Is(err, io.EOF) {
		s.failed = true
	}

	return err
}

// explain adds errStorageRead to err when the storage failed. It adds no text of the
// storage, but err can already hold such a text.
func (s *sealedStateReader) explain(err error) error {
	if err == nil || !s.failed {
		return err
	}

	return fmt.Errorf("%w: %w", errStorageRead, err)
}

// explainedStateReader is the opened content of source. Each error says when the storage is
// the cause.
type explainedStateReader struct {
	io.ReadCloser

	source *sealedStateReader
}

// Read implements io.Reader.
func (r *explainedStateReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)

	return n, r.source.explain(err)
}
