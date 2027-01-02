// Package filesetstore holds the rules of the table of file sets that the
// SQLite and PostgreSQL adapters share. An adapter gives the rows of one
// transaction (Tx). A row is untrusted when it is read, because another version
// of the server can have written it.
package filesetstore

import (
	"context"
	"crypto/md5" // #nosec G501 // The MD5 is an integrity check of a stored blob, not a security check.
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// ErrCorrupt reports a stored row that does not pass the checks of a file set.
// The adapters do not serve such a row.
var ErrCorrupt = errors.New("stored file set is not valid")

// Row is one row of the table file_sets, with the name of its namespace. Its
// fields are the fields of the generated rows of both adapters. Times are Unix
// milliseconds.
type Row struct {
	Namespace    string
	Tool         string
	UnitID       string
	Item         string
	Manifest     []byte
	TarSize      int64
	ItemKeyID    string
	CreatedBy    string
	CreatedAtMs  int64
	TarBlob      string
	StoredSize   int64
	StoredMd5    []byte
	RedactedAtMs int64
}

// Tx is the access of the rules to the rows, in one transaction. A write
// transaction checked the fence of its namespace, and it holds the namespace
// until its end, so no other write changes a row between a read and a write.
type Tx interface {
	jobstore.RedactItemTx
	// LiveUnit reports whether the unit is live in its namespace.
	LiveUnit(ctx context.Context, u history.Unit) (bool, error)
	// FileSet returns the row of the item, and false when none exists.
	FileSet(ctx context.Context, item history.ItemRef) (Row, bool, error)
	// NextUnredacted returns the next committed row with no redaction.
	NextUnredacted(ctx context.Context, u history.Unit, after string) (Row, bool, error)
	// InsertFileSet stores r. It reads the namespace ID from the name.
	InsertFileSet(ctx context.Context, r *Row) error
	// CommitFileSet writes the tar file of r, only when the row has none. It
	// returns the number of rows that changed.
	CommitFileSet(ctx context.Context, r *Row) (int64, error)
	// MarkFileSet writes the time of the redaction of r, only when the row has
	// none. It returns the number of rows that changed.
	MarkFileSet(ctx context.Context, r *Row) (int64, error)
}

// Runner opens the transactions of an adapter.
type Runner interface {
	// Write runs fn in one write transaction that checks the fence first.
	Write(ctx context.Context, fence namespace.Fence, fn func(Tx) error) error
	// Read runs fn in one read transaction.
	Read(ctx context.Context, fn func(Tx) error) error
}

// Store is filesets.Store over the transactions of an adapter.
type Store struct {
	run Runner
}

var _ filesets.Store = (*Store)(nil)

// New returns the store of an adapter.
func New(run Runner) *Store { return &Store{run: run} }

// Reserve implements filesets.Store.
func (s *Store) Reserve(ctx context.Context, r filesets.Reserve, fence namespace.Fence) (filesets.Record, error) {
	if err := r.Validate(); err != nil {
		return filesets.Record{}, fmt.Errorf("reserve file set: %w", err)
	}

	return s.write(ctx, r.Ref, fence, func(tx Tx, row *Row, found bool) (filesets.Record, error) {
		if err := checkUnit(ctx, tx, r.Ref.Unit); err != nil {
			return filesets.Record{}, err
		}

		if found {
			return stored(row)
		}

		return reserve(ctx, tx, &r, fence)
	})
}

// checkUnit returns filesets.ErrUnitNotFound for a unit that is not live.
func checkUnit(ctx context.Context, tx Tx, u history.Unit) error {
	live, err := tx.LiveUnit(ctx, u)
	if err != nil {
		return err
	}

	if !live {
		return filesets.ErrUnitNotFound
	}

	return nil
}

func reserve(ctx context.Context, tx Tx, r *filesets.Reserve, fence namespace.Fence) (filesets.Record, error) {
	ref, err := r.Ref.Item().KeyRef()
	if err != nil {
		return filesets.Record{}, fmt.Errorf("item key of file set: %w", err)
	}

	if err = r.Key.CheckItem(ref); err != nil {
		return filesets.Record{}, fmt.Errorf("%w: item key of file set: %w", filesets.ErrInvalid, err)
	}

	key, err := tx.ItemKeys(fence).CreateItemKey(ctx, r.Key)
	if err != nil {
		return filesets.Record{}, fmt.Errorf("make item key of file set: %w", err)
	}

	row := Row{
		Namespace: r.Ref.Unit.Namespace.String(), Tool: r.Ref.Unit.Tool, UnitID: r.Ref.Unit.ID, Item: ref.Item,
		Manifest: r.Manifest, TarSize: r.TarSize, ItemKeyID: string(key.ID),
		CreatedBy: r.CreatedBy, CreatedAtMs: r.CreatedAt.UnixMilli(), TarBlob: "", StoredSize: 0,
		StoredMd5: []byte{}, RedactedAtMs: 0,
	}

	if err := tx.InsertFileSet(ctx, &row); err != nil {
		return filesets.Record{}, err
	}

	return Decode(&row)
}

// Commit implements filesets.Store.
func (s *Store) Commit(
	ctx context.Context, ref filesets.Ref, blobOf filesets.Stored, fence namespace.Fence,
) (filesets.Record, error) {
	if err := errors.Join(ref.Validate(), blobOf.Validate()); err != nil {
		return filesets.Record{}, fmt.Errorf("commit file set: %w", err)
	}

	return s.write(ctx, ref, fence, func(tx Tx, row *Row, found bool) (filesets.Record, error) {
		if !found {
			return filesets.Record{}, filesets.ErrNotFound
		}

		if err := checkUnit(ctx, tx, ref.Unit); err != nil {
			return filesets.Record{}, err
		}

		rec, err := stored(row)
		if err != nil || rec.Committed() {
			return rec, err
		}

		row.TarBlob, row.StoredSize, row.StoredMd5 = blobOf.Attempt, blobOf.Digest.Size, blobOf.Digest.MD5[:]

		n, err := tx.CommitFileSet(ctx, row)
		if err != nil {
			return filesets.Record{}, err
		}

		// Defense in depth: the transaction holds the namespace and read a row
		// with no tar file. This check stays so that a second commit never
		// replaces the first one when that lock changes.
		if n != 1 {
			return filesets.Record{}, fmt.Errorf("%w: another commit changed the file set", ErrCorrupt)
		}

		return Decode(row)
	})
}

// stored returns the record of row, with history.ErrRedacted for a redacted one.
func stored(row *Row) (filesets.Record, error) {
	rec, err := Decode(row)
	if err != nil {
		return filesets.Record{}, err
	}

	if !rec.RedactedAt.IsZero() {
		return rec, fmt.Errorf("file set: %w", history.ErrRedacted)
	}

	return rec, nil
}

// CheckUnit implements filesets.Store.
func (s *Store) CheckUnit(ctx context.Context, u history.Unit) error {
	return s.run.Read(ctx, func(tx Tx) error { return checkUnit(ctx, tx, u) })
}

// NextUnredacted implements filesets.Store.
func (s *Store) NextUnredacted(ctx context.Context, u history.Unit, after string) (filesets.Record, bool, error) {
	if u.Validate() != nil || (after != "" && (filesets.Ref{Unit: u, Digest: "sha256:" + after}).Validate() != nil) {
		return filesets.Record{}, false, filesets.ErrInvalid
	}
	var rec filesets.Record
	err := s.run.Read(ctx, func(tx Tx) error {
		row, found, err := tx.NextUnredacted(ctx, u, after)
		if err != nil || !found {
			return err
		}
		rec, err = Decode(&row)
		if err != nil {
			return err
		}
		// Defense in depth: check the scope and progress even if the query changes.
		if rec.Ref.Unit != u || row.Item <= after || !rec.Committed() || !rec.RedactedAt.IsZero() {
			return ErrCorrupt
		}
		return nil
	})
	if err != nil {
		return filesets.Record{}, false, err
	}
	found := rec.Committed()
	return rec, found, nil
}

// Get implements filesets.Store.
func (s *Store) Get(ctx context.Context, ref filesets.Ref) (filesets.Record, error) {
	if ref.Validate() != nil {
		return filesets.Record{}, filesets.ErrNotFound
	}

	var out filesets.Record

	err := s.run.Read(ctx, func(tx Tx) error {
		row, found, err := tx.FileSet(ctx, ref.Item())
		if err != nil {
			return err
		}

		if !found {
			return filesets.ErrNotFound
		}

		out, err = Decode(&row)
		if err != nil {
			return err
		}

		if !out.Committed() {
			return filesets.ErrNotFound
		}

		return nil
	})
	if err != nil {
		return filesets.Record{}, err
	}

	return out, nil
}

// RedactItem implements filesets.Store.
func (s *Store) RedactItem(
	ctx context.Context, r history.Redaction, targets []string, e audit.Entry, fence namespace.Fence,
) (history.Redaction, error) {
	in := jobstore.RedactInput{Redaction: r, Entry: e, Fence: fence, Targets: targets}
	if err := in.Check(secret.ItemKindFileSet); err != nil {
		return history.Redaction{}, err
	}

	var out history.Redaction

	err := s.run.Write(ctx, fence, func(tx Tx) error {
		target, err := targetOf(ctx, tx, &in)
		if err != nil {
			return err
		}

		out, err = jobstore.RedactIn(ctx, tx, &in, &target)

		return err
	})
	if errors.Is(err, history.ErrRedacted) {
		return out, err
	}

	if err != nil {
		return history.Redaction{}, err
	}

	return out, nil
}

// write runs fn on the row of ref in one write transaction.
//
// Defense in depth: the transaction checks the version of the fence, and not
// that the fence is for the namespace of the unit. The check here stays so that
// no caller writes a file set under the fence of another namespace.
func (s *Store) write(
	ctx context.Context, ref filesets.Ref, fence namespace.Fence,
	fn func(tx Tx, row *Row, found bool) (filesets.Record, error),
) (filesets.Record, error) {
	if ref.Unit.Namespace != fence.Namespace {
		return filesets.Record{}, namespace.ErrFenced
	}

	var out filesets.Record

	err := s.run.Write(ctx, fence, func(tx Tx) error {
		row, found, err := tx.FileSet(ctx, ref.Item())
		if err != nil {
			return err
		}

		out, err = fn(tx, &row, found)

		return err
	})
	if errors.Is(err, history.ErrRedacted) {
		return out, err
	}

	if err != nil {
		return filesets.Record{}, err
	}

	return out, nil
}

// targetOf finds the file set that in names.
func targetOf(ctx context.Context, tx Tx, in *jobstore.RedactInput) (jobstore.RedactTarget, error) {
	row, found, err := tx.FileSet(ctx, in.Redaction.Item)
	if err != nil {
		return jobstore.RedactTarget{}, err
	}

	if !found {
		return jobstore.RedactTarget{}, fmt.Errorf("file set: %w", history.ErrItemNotFound)
	}

	rec, err := Decode(&row)
	if err != nil {
		return jobstore.RedactTarget{}, err
	}

	return jobstore.RedactTarget{
		What: "file set", ItemKey: rec.ItemKey,
		Rule: func() error { return filesets.CheckRedaction(&rec, in.Redaction.Blobs) },
		Mark: func() error {
			return mark(ctx, tx, &row, in.Redaction.At)
		},
	}, nil
}

// MarkAgain writes the time of a past redaction on a restored file set.
// A backup taken during the upload has no tar file to mark. The caller
// shreds its key even in that case.
func MarkAgain(ctx context.Context, tx Tx, r *history.Redaction) error {
	row, found, err := tx.FileSet(ctx, r.Item)
	if err != nil {
		return err
	}

	if !found || row.TarBlob == "" || row.RedactedAtMs != 0 {
		return nil
	}

	return mark(ctx, tx, &row, r.At)
}

func mark(ctx context.Context, tx Tx, row *Row, at time.Time) error {
	row.RedactedAtMs = at.UnixMilli()

	n, markErr := tx.MarkFileSet(ctx, row)
	if markErr != nil {
		return markErr
	}

	// Defense in depth: the transaction read a row with no mark. This
	// check stays so that no redaction is stored without its mark.
	if n != 1 {
		return fmt.Errorf("%w: another write changed the file set", ErrCorrupt)
	}

	return nil
}

// Decode reads a row. A row that breaks a rule of a file set is ErrCorrupt.
func Decode(r *Row) (filesets.Record, error) {
	ref, err := filesets.RefOf(history.ItemRef{
		Unit: history.Unit{Namespace: namespace.Name(r.Namespace), Tool: r.Tool, ID: r.UnitID},
		Kind: secret.ItemKindFileSet, Item: r.Item,
	})
	if err != nil {
		return filesets.Record{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	key, err := secret.ParseItemKeyID(r.ItemKeyID)
	if err != nil {
		return filesets.Record{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	rec := filesets.Record{
		CreatedAt: time.UnixMilli(r.CreatedAtMs).UTC(), RedactedAt: time.Time{}, Ref: ref, CreatedBy: r.CreatedBy,
		ItemKey: key, TarSize: r.TarSize,
		Stored:   filesets.Stored{Attempt: r.TarBlob, Digest: blob.Digest{Size: r.StoredSize, MD5: [md5.Size]byte{}}},
		Manifest: r.Manifest,
	}

	if err := checkRecord(r, &rec); err != nil {
		return filesets.Record{}, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}

	if r.RedactedAtMs != 0 {
		rec.RedactedAt = time.UnixMilli(r.RedactedAtMs).UTC()
	}

	return rec, nil
}

// checkRecord checks the values of rec, and reads the MD5 of its tar file.
func checkRecord(r *Row, rec *filesets.Record) error {
	if err := rec.Validate(); err != nil {
		return err
	}

	switch {
	case !rec.Committed() && (r.StoredSize != 0 || len(r.StoredMd5) != 0 || r.RedactedAtMs != 0):
		return fmt.Errorf("%w: a file set with no tar file has a size or a redaction", filesets.ErrInvalid)
	case !rec.Committed():
		return nil
	case len(r.StoredMd5) != md5.Size:
		return fmt.Errorf("%w: the MD5 of the tar file", filesets.ErrInvalid)
	}

	copy(rec.Stored.Digest.MD5[:], r.StoredMd5)

	return rec.Stored.Validate()
}
