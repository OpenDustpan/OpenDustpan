package stack

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
)

// ErrStateChanged reports a write that expects a current state, when the
// current state of the stack is another one.
var ErrStateChanged = errors.New("the state of the stack changed since the server checked this write")

// StateDigest names the content of one saved state of a stack: the SHA-256 of
// the stored checkpoint in hexadecimal. The empty digest means that the stack
// has no state.
type StateDigest string

// StateDigestOf returns the digest of a checkpoint with the content digest sum.
func StateDigestOf(sum [sha256.Size]byte) StateDigest {
	return StateDigest(hex.EncodeToString(sum[:]))
}

// CheckImport returns the error with which Import refuses in before it creates
// an update, or nil.
func (s *Updates) CheckImport(in CheckpointInput) error {
	_, err := s.validate(in)

	return err
}

// StoredState returns the saved checkpoint of version of the stack ref, or the
// last saved one for the version 0. Its deployment is the one that Export
// serves. It never reads a running journal. It returns ErrNoState when there is
// no such checkpoint.
//
// It calls reserve with the memory that the deployment needs, before it reads
// the deployment. An error of reserve stops the read, and StoredState returns it
// wrapped. A nil reserve reserves nothing.
func (s *Updates) StoredState(
	ctx context.Context, ref Ref, version int64, reserve func(int64) error,
) (Checkpoint, error) {
	var (
		cp  Checkpoint
		err error
	)

	if version == 0 {
		cp, err = s.checkpoints.LatestCheckpoint(ctx, ref)
	} else {
		cp, err = s.checkpoints.CheckpointByVersion(ctx, ref, version)
	}

	if err != nil {
		return Checkpoint{}, fmt.Errorf("stored state of %s: %w", ref, err)
	}

	bound := s.boundOf(cp)

	if reserve != nil {
		if err = reserve(bound.memory(cp)); err != nil {
			return Checkpoint{}, fmt.Errorf("reserve memory for a stored state of %s: %w", ref, err)
		}
	}

	bl, err := s.blobs.scope(cp.NamespaceID, cp.StackID)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("stored state of %s: %w", ref, err)
	}

	resolved, err := s.resolveWithin(ctx, bl, cp, bound)
	if err != nil {
		// The answer does not name the file. An operator needs the key to put the
		// file back.
		if ctx.Err() == nil {
			s.logger.WarnContext(ctx, "stored state not readable",
				slog.String("stack", ref.String()), slog.String("blob_key", loggedKey(cp.BlobKey)))
		}

		return Checkpoint{}, fmt.Errorf("stored state of %s: %w", ref, err)
	}

	return innerDeployment(resolved), nil
}

// loggedKey returns the key k for a log line. A stored row can hold any text, so a
// text that is not a key does not reach the log. A valid key has no line break and no
// hidden character.
func loggedKey(k blob.Key) string {
	if _, err := blob.ParseKey(k.String()); err != nil {
		return "(invalid)"
	}

	return k.String()
}

// ImportExpecting works as Import, and also saves the state only if the
// current state of the stack is still current. The store checks it in the
// transaction that writes the row of the checkpoint. A mismatch fails with
// ErrStateChanged: the import update ends failed and saves no state.
func (s *Updates) ImportExpecting(
	ctx context.Context, ref Ref, subject string, in CheckpointInput, current StateDigest,
) (Update, error) {
	return s.importState(ctx, ref, subject, in, &current)
}

// RestoreExpecting restores source, a checkpoint that StoredState returned, as
// Restore does with its version. It writes only what the caller read: a version
// that now holds another checkpoint fails with ErrStateChanged before any
// restore exists. A current state other than current fails with ErrStateChanged
// in the transaction that writes the row of the checkpoint: the restore update
// ends failed and saves no state.
func (s *Updates) RestoreExpecting(
	ctx context.Context, source Checkpoint, subject string, current StateDigest, e audit.Entry,
) (Update, error) {
	from, err := s.Get(ctx, source.Ref, source.Update)
	if err != nil {
		return Update{}, fmt.Errorf("restore %s: %w", source.Ref, err)
	}

	digest := StateDigestOf(source.Digest)

	return s.restoreState(ctx, source.Ref, from.Version, subject, restoreWrite{
		entry: e, source: &digest, current: &current,
	})
}

// restoreWrite is the audit entry of a restore and the states that it expects.
// A nil state means that the restore expects none.
type restoreWrite struct {
	entry   audit.Entry
	source  *StateDigest
	current *StateDigest
}

// readBound is the largest size of each part of one stored checkpoint that a read
// takes: the stored gzip bytes and the content.
type readBound struct {
	blob    int64
	content int64
}

// boundOf returns the bound of a read of the row cp: the sizes in the row. A size
// that no save can have gives the largest size.
func (s *Updates) boundOf(cp Checkpoint) readBound {
	return readBound{
		blob: sizeWithin(cp.BlobSize, s.storedLimit()), content: sizeWithin(cp.Size, int64(s.maxCheckpoints)),
	}
}

// sizeWithin returns n, or largest when n is not from 1 to largest.
func sizeWithin(n, largest int64) int64 {
	if n < 1 || n > largest {
		return largest
	}

	return n
}

// memory returns the bytes that a read of cp within b holds: the stored bytes,
// the content, and for a sequenced save the deployment that the read takes out of
// its envelope.
func (b readBound) memory(cp Checkpoint) int64 {
	n := b.blob + b.content
	if cp.Sequence > 0 {
		n += b.content
	}

	return n
}

// resolveWithin is resolveCheckpoint for a read whose memory is reserved. It takes
// no more than b, so a row with a size that is too small fails with
// ErrCheckpointMismatch and never holds memory that no reserve covers.
func (s *Updates) resolveWithin(
	ctx context.Context, bl *scopedBlobs, cp Checkpoint, b readBound,
) (Checkpoint, error) {
	return s.resolveBy(ctx, bl, cp, b.gunzip)
}

// resolveSource resolves the row src that a restore copies. With a source that is
// not nil, the caller holds the reserve of StoredState for the same row, and the
// read stays in it.
func (s *Updates) resolveSource(
	ctx context.Context, bl *scopedBlobs, src Checkpoint, source *StateDigest,
) (Checkpoint, error) {
	if source != nil {
		return s.resolveWithin(ctx, bl, src, s.boundOf(src))
	}

	return s.resolveCheckpoint(ctx, bl, src)
}

// gunzip decompresses the stored bytes raw within b, and closes raw.
func (b readBound) gunzip(raw io.ReadCloser) ([]byte, error) {
	stored, readErr := readWithin(raw, b.blob)
	if err := errors.Join(readErr, raw.Close()); err != nil {
		return nil, err
	}

	gz, err := gzip.NewReader(bytes.NewReader(stored))
	if err != nil {
		return nil, fmt.Errorf("decompress checkpoint: %w", err)
	}

	content, readErr := readWithin(gz, b.content)
	if err := errors.Join(readErr, gz.Close()); err != nil {
		return nil, err
	}

	return content, nil
}

// readWithin reads r to its end into one buffer of limit bytes. More content
// fails with ErrCheckpointMismatch.
func readWithin(r io.Reader, limit int64) ([]byte, error) {
	// The byte above the limit shows that r holds more. The loop keeps the error of
	// r apart from the end of r: a gzip stream that is cut ends with
	// io.ErrUnexpectedEOF.
	buf, n := make([]byte, limit+1), 0

	for n < len(buf) {
		got, err := r.Read(buf[n:])
		n += got

		if errors.Is(err, io.EOF) && n < len(buf) {
			return buf[:n:n], nil
		}

		if err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read a stored checkpoint: %w", err)
		}
	}

	return nil, ErrCheckpointMismatch
}
