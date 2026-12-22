// Package snapshotstore holds the rules of the source snapshot tables that the
// SQLite and PostgreSQL adapters share: which snapshot is live, how a fetch
// ends, and the check of a stored row. An adapter gives the rows of one
// transaction (Tx). A row is untrusted when it is read, because another
// version of the server can have written it.
package snapshotstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// The values of the column state.
const (
	stateFetching = "fetching"
	stateReady    = "ready"
	stateFailed   = "failed"
	stateDeleting = "deleting"
)

// ErrCorrupt reports a stored row that does not pass the checks of a snapshot.
// The adapters do not serve such a row.
var ErrCorrupt = errors.New("stored source snapshot is not valid")

// Row is one row of the table source_snapshots, with the name of its
// namespace. Its fields are the fields of the generated rows of both adapters,
// so an adapter converts one to the other. Times are Unix milliseconds.
type Row struct {
	ID          string
	NamespaceID string
	Namespace   string
	SnapshotKey string
	Request     string
	State       string
	PackBlob    string
	PackSha256  string
	PackSize    int64
	Reason      string
	CreatedAtMs int64
	EndedAtMs   int64
	// FetchEnded is 1 when the durable operation of the fetch is at its end.
	FetchEnded int64
}

// Tx is the access of the rules to the rows, in one write transaction that
// checked the fence of its namespace. The isolation of a PostgreSQL transaction
// must be READ COMMITTED, so that each statement sees the rows that other
// transactions committed.
type Tx interface {
	// NowMs returns the time of the database.
	NowMs(ctx context.Context) (int64, error)
	// Live returns the row of the namespace with the key whose state is not
	// failed, and false when none exists. It locks the row until the end of
	// the transaction.
	Live(ctx context.Context, ns namespace.Name, key string) (Row, bool, error)
	// Row returns the row id of the namespace and locks it, and false when
	// none exists.
	Row(ctx context.Context, ns namespace.Name, id string) (Row, bool, error)
	// Insert stores r, and reports false when a live row of the namespace has
	// the key. It reads the namespace ID from the name.
	Insert(ctx context.Context, r *Row) (bool, error)
	// Link links the snapshot to the job at the time atMs, or just after
	// the last link of the job when that is later. A second call changes the
	// time only.
	Link(ctx context.Context, id, job string, atMs int64) error
	// Move writes the state, the pack, the reason and the end time of r. It
	// returns source.ErrConflict when the state of the row is not from.
	Move(ctx context.Context, r *Row, from string) error
	// InUse reports whether an open job names the snapshot, or whether the
	// link of a job or the end of a job is at beforeMs or later.
	InUse(ctx context.Context, id string, beforeMs int64) (bool, error)
	// Delete removes the row and its links.
	Delete(ctx context.Context, id string) error
}

// Begin implements source.Store.Begin over tx.
func Begin(
	ctx context.Context, tx Tx, r *source.Request, job string, fence namespace.Fence,
) (source.Snapshot, bool, error) {
	var none source.Snapshot

	if err := checkBegin(r, job, fence); err != nil {
		return none, false, err
	}

	row, created, err := liveRow(ctx, tx, r)
	if err != nil {
		return none, false, err
	}

	s, err := Decode(&row)
	if err != nil {
		return none, false, err
	}

	now, err := tx.NowMs(ctx)
	if err != nil {
		return none, false, err
	}

	err = tx.Link(ctx, row.ID, job, now)
	if err != nil {
		return none, false, err
	}

	return s, created, nil
}

// checkBegin checks the input of Begin.
//
// Defense in depth: the transaction of the adapter checks the version of the
// fence, and not that the fence is for the namespace of the request. This
// check stays so that no caller writes a snapshot under the fence of another
// namespace.
func checkBegin(r *source.Request, job string, fence namespace.Fence) error {
	if err := r.ValidateStored(); err != nil {
		return fmt.Errorf("begin source snapshot: %w", err)
	}

	if err := source.CheckJob(job); err != nil {
		return fmt.Errorf("begin source snapshot: %w", err)
	}

	if fence.Namespace != r.Namespace {
		return namespace.ErrFenced
	}

	return nil
}

// beginTries is the number of times that Begin looks for a live row and inserts
// one. A try fails only when another transaction inserts a live row and a third
// one ends or deletes it before this one reads it.
const beginTries = 5

// liveRow returns the live row of r, or inserts one. When another transaction
// inserts the row first, the insert reports false and the next try reads that
// row.
func liveRow(ctx context.Context, tx Tx, r *source.Request) (Row, bool, error) {
	key := source.SnapshotKey(r)

	for range beginTries {
		row, found, err := tx.Live(ctx, r.Namespace, key)
		if err != nil {
			return Row{}, false, err
		}

		if found && !lostFetch(&row) {
			return row, false, nil
		}

		if found {
			// The key is free after this, so the insert below makes a new
			// snapshot and the job gets a new fetch.
			row.State, row.Reason = stateFailed, reasonLostFetch

			if endErr := end(ctx, tx, &row); endErr != nil {
				return Row{}, false, endErr
			}
		}

		made, err := insert(ctx, tx, r, key)
		if err != nil {
			return Row{}, false, err
		}

		if made {
			// The transaction holds the new row, so no other one ends it
			// before this read.
			row, _, err = tx.Live(ctx, r.Namespace, key)

			return row, true, err
		}
	}

	return Row{}, false, fmt.Errorf("%w: the live snapshot of the commit changed; start again", source.ErrConflict)
}

// reasonLostFetch is the reason of a snapshot whose fetch ended with no result.
const reasonLostFetch = "the fetch of the code ended without a result, after too many attempts"

// lostFetch reports whether the durable operation of the fetch ended and wrote
// no result: a runner can end an operation with no call of its handler, for
// example after too many holders stopped. No other fetch of the snapshot starts,
// so without this rule the commit would stay blocked.
func lostFetch(r *Row) bool {
	return r.State == stateFetching && r.FetchEnded != 0
}

// insert stores a new row for r, and reports false when a live row exists.
func insert(ctx context.Context, tx Tx, r *source.Request, key string) (bool, error) {
	request, err := encodeRequest(r)
	if err != nil {
		return false, err
	}

	now, err := tx.NowMs(ctx)
	if err != nil {
		return false, err
	}

	return tx.Insert(ctx, &Row{
		ID: ident.NewID(source.SnapshotIDPrefix), NamespaceID: "", Namespace: r.Namespace.String(), SnapshotKey: key,
		Request: request, State: stateFetching, PackBlob: "", PackSha256: "", PackSize: 0, Reason: "",
		CreatedAtMs: now, EndedAtMs: 0, FetchEnded: 0,
	})
}

// Complete implements source.Store.Complete over tx.
func Complete(ctx context.Context, tx Tx, id string, p source.Pack, fence namespace.Fence) error {
	if err := p.Validate(); err != nil {
		return fmt.Errorf("complete source snapshot: %w", err)
	}

	row, err := lockedRow(ctx, tx, id, fence)
	if err != nil {
		return err
	}

	// A job can have the failure of a lost fetch already, so the snapshot never
	// gets ready after it.
	if lostFetch(&row) {
		return fmt.Errorf("%w: the fetch of snapshot %s is at its end", source.ErrConflict, id)
	}

	switch row.State {
	case stateFetching:
	case stateReady:
		if (source.Pack{Blob: row.PackBlob, SHA256: row.PackSha256, Size: row.PackSize}) == p {
			return nil
		}

		return fmt.Errorf("%w: snapshot %s has another pack", source.ErrConflict, id)
	default:
		return fmt.Errorf("%w: snapshot %s is %s", source.ErrConflict, id, row.State)
	}

	row.State, row.PackBlob, row.PackSha256, row.PackSize = stateReady, p.Blob, p.SHA256, p.Size

	return end(ctx, tx, &row)
}

// Fail implements source.Store.Fail over tx.
func Fail(ctx context.Context, tx Tx, id, reason string, fence namespace.Fence) error {
	if err := source.CheckReason(reason); err != nil {
		return fmt.Errorf("fail source snapshot: %w", err)
	}

	row, err := lockedRow(ctx, tx, id, fence)
	if err != nil {
		return err
	}

	switch row.State {
	case stateFetching:
	case stateFailed:
		return nil
	default:
		return fmt.Errorf("%w: snapshot %s is %s", source.ErrConflict, id, row.State)
	}

	// A job can have the reason of a lost fetch already, so it stays.
	if lostFetch(&row) {
		reason = reasonLostFetch
	}

	row.State, row.Reason = stateFailed, reason

	return end(ctx, tx, &row)
}

// Retire implements source.SweepStore.Retire over tx. The lock of the row makes a
// concurrent Begin wait, so no job links to a snapshot that Retire ends.
func Retire(ctx context.Context, tx Tx, id string, before time.Time, fence namespace.Fence) error {
	row, err := lockedRow(ctx, tx, id, fence)
	if err != nil {
		return err
	}

	if row.State == stateDeleting {
		return nil
	}

	// Each snapshot has a link from its creation, so the links also cover the
	// time of the creation.
	used, err := tx.InUse(ctx, id, before.UnixMilli())
	if err != nil {
		return err
	}

	if used {
		return fmt.Errorf("%w: snapshot %s is in use, or was in use a short time ago", source.ErrConflict, id)
	}

	from := row.State
	row.State, row.PackBlob, row.PackSha256, row.PackSize, row.Reason = stateDeleting, "", "", 0, ""

	return tx.Move(ctx, &row, from)
}

// Delete implements source.SweepStore.Delete over tx.
func Delete(ctx context.Context, tx Tx, id string, fence namespace.Fence) error {
	row, err := lockedRow(ctx, tx, id, fence)
	if err != nil {
		return err
	}

	if row.State != stateDeleting {
		return fmt.Errorf("%w: the retention did not retire snapshot %s", source.ErrConflict, id)
	}

	return tx.Delete(ctx, id)
}

// ValidLookup reports whether a snapshot with this ID can exist in a namespace
// with this name. A database refuses some other texts with an error of its own.
func ValidLookup(ns namespace.Name, id string) bool {
	_, err := namespace.ParseName(ns.String())

	return err == nil && source.ValidID(id)
}

// ValidJobLookup reports whether a job with this ID can have a snapshot in a
// namespace with this name.
func ValidJobLookup(ns namespace.Name, job string) bool {
	_, err := namespace.ParseName(ns.String())

	return err == nil && source.CheckJob(job) == nil
}

// lockedRow returns the row id of the namespace of the fence.
func lockedRow(ctx context.Context, tx Tx, id string, fence namespace.Fence) (Row, error) {
	if !source.ValidID(id) {
		return Row{}, source.ErrNotFound
	}

	row, found, err := tx.Row(ctx, fence.Namespace, id)
	if err != nil {
		return Row{}, err
	}

	if !found {
		return Row{}, source.ErrNotFound
	}

	return row, nil
}

// end writes the end of the fetch of row at the time of the database.
func end(ctx context.Context, tx Tx, row *Row) error {
	now, err := tx.NowMs(ctx)
	if err != nil {
		return err
	}

	row.EndedAtMs = now

	return tx.Move(ctx, row, stateFetching)
}

// requestDoc is the stored form of a source.Request. The namespace is a column
// of the row.
type requestDoc struct {
	Connection string          `json:"connection"`
	Repository string          `json:"repository"`
	Commit     string          `json:"commit"`
	Format     string          `json:"format"`
	Filter     json.RawMessage `json:"filter"`
}

// encodeRequest returns the JSON of r.
func encodeRequest(r *source.Request) (string, error) {
	filter, err := portsource.EncodeFilter(r.Filter)
	if err != nil {
		return "", fmt.Errorf("encode the source filter: %w", err)
	}

	b, err := json.Marshal(requestDoc{
		Connection: r.Connection, Repository: r.Repository, Commit: r.Commit, Format: string(r.Format),
		Filter: json.RawMessage(filter),
	})
	if err != nil {
		return "", fmt.Errorf("encode source request: %w", err)
	}

	return string(b), nil
}

// decodeRequest reads the JSON of a request of the namespace ns. It refuses an
// unknown field, data after the document and a request that is not valid.
func decodeRequest(ns, text string) (source.Request, error) {
	var (
		none source.Request
		doc  requestDoc
	)

	d := json.NewDecoder(bytes.NewReader([]byte(text)))
	d.DisallowUnknownFields()

	if err := d.Decode(&doc); err != nil {
		return none, fmt.Errorf("%w: request", ErrCorrupt)
	}

	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return none, fmt.Errorf("%w: data after the request", ErrCorrupt)
	}

	filter, err := portsource.DecodeFilter(string(doc.Filter))
	if err != nil {
		return none, fmt.Errorf("%w: source filter", ErrCorrupt)
	}

	r := source.Request{
		Namespace: namespace.Name(ns), Connection: doc.Connection, Repository: doc.Repository, Commit: doc.Commit,
		Format: source.ObjectFormat(doc.Format), Filter: filter,
	}
	if err = r.ValidateStored(); err != nil {
		return none, fmt.Errorf("%w: request", ErrCorrupt)
	}

	return r, nil
}

// Decode returns the snapshot of a stored row. It returns ErrCorrupt for a row
// that the rules of this package do not write, and ErrNotFound for a snapshot that
// the retention deletes. The error names the ID only.
func Decode(row *Row) (source.Snapshot, error) {
	var none source.Snapshot

	if row.State == stateDeleting {
		return none, source.ErrNotFound
	}

	r, err := decodeRequest(row.Namespace, row.Request)
	if err != nil {
		return none, fmt.Errorf("read source snapshot %s: %w", row.ID, err)
	}

	// Two jobs share a snapshot by its key, so a row whose request does not
	// give its key would run the code of another commit.
	if !source.ValidID(row.ID) || row.SnapshotKey != source.SnapshotKey(&r) {
		return none, fmt.Errorf("read source snapshot %s: %w: key", row.ID, ErrCorrupt)
	}

	s := source.Snapshot{
		ID: row.ID, NamespaceID: namespace.ID(row.NamespaceID), Request: r,
		Pack:       source.Pack{Blob: "", SHA256: "", Size: 0},
		Submodules: nil, LargeFiles: nil, Ready: false, Failed: "",
		CreatedAt: time.UnixMilli(row.CreatedAtMs).UTC(), EndedAt: time.Time{},
	}

	if lostFetch(row) {
		s.Failed = reasonLostFetch

		return s, nil
	}

	if row.State == stateFetching {
		return s, nil
	}

	s.EndedAt = time.UnixMilli(row.EndedAtMs).UTC()

	switch row.State {
	case stateReady:
		s.Pack = source.Pack{Blob: row.PackBlob, SHA256: row.PackSha256, Size: row.PackSize}
		s.Ready = true
		err = s.Pack.Validate()
	case stateFailed:
		s.Failed = row.Reason
		err = source.CheckReason(row.Reason)
	default:
		err = ErrCorrupt
	}

	if err != nil {
		return none, fmt.Errorf("read source snapshot %s: %w: state", row.ID, ErrCorrupt)
	}

	return s, nil
}
