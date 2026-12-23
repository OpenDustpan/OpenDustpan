package gatestore

import (
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Records is gate.Records over a Runner.
type Records struct {
	run Runner
}

var _ gate.Records = (*Records)(nil)

// These assertions do not catch a regression: pkg/gate/id.go already asserts the same interfaces.
// They make musttag see the text form of gate.SchemaVersion when it runs on a package set
// without pkg/gate. That is why this file imports encoding.
var (
	_ encoding.TextMarshaler   = gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}
	_ encoding.TextUnmarshaler = (*gate.SchemaVersion)(nil)
)

// checkRecord returns gate.ErrInvalid for a record whose ID or namespace is
// not valid, or whose fence is not the fence of its namespace.
func checkRecord(r gate.Record, fence namespace.Fence) error {
	if _, err := gate.ParseRecordID(string(r.ID)); err != nil {
		return err
	}

	if r.Namespace != audit.ServerScope {
		if _, err := namespace.ParseName(r.Namespace.String()); err != nil {
			return fmt.Errorf("%w: record namespace: %w", gate.ErrInvalid, err)
		}
	}

	return checkFenceOf(r.Namespace, fence)
}

func recordRow(r gate.Record, refusalKey string) (RecordRow, error) {
	b, err := marshalRecord(&r)
	if err != nil {
		return RecordRow{}, fmt.Errorf("encode record %s: %w", r.ID, err)
	}

	return RecordRow{
		ID: string(r.ID), Point: string(r.Point), ChangeKind: string(r.Change.Kind), ChangeID: r.Change.ID,
		AtMs: r.At.UnixMilli(), LastAtMs: r.LastAt.UnixMilli(), Count: int64(r.Count), RefusalKey: refusalKey,
		Body: string(b),
	}, nil
}

func decodeRecord(body string) (gate.Record, error) {
	var r gate.Record
	if err := unmarshalRecord([]byte(body), &r); err != nil {
		return gate.Record{}, fmt.Errorf("decode record: %w", err)
	}

	return r, nil
}

func decodeRecords(bodies []string) ([]gate.Record, error) {
	out := make([]gate.Record, 0, len(bodies))

	for _, b := range bodies {
		r, err := decodeRecord(b)
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, nil
}

// Put implements gate.Records.
func (s *Records) Put(ctx context.Context, r gate.Record, fence namespace.Fence) error {
	if err := checkRecord(r, fence); err != nil {
		return err
	}

	row, err := recordRow(r, "")
	if err != nil {
		return err
	}

	return s.run.WriteRecord(ctx, r.Namespace, fence, func(tx Tx) error {
		return insertRecord(ctx, tx, r.Namespace, row)
	})
}

// insertRecord stores row as a record of ns. It returns gate.ErrConflict for
// a used ID and namespace.ErrNotFound for a namespace that does not exist.
func insertRecord(ctx context.Context, tx Tx, ns namespace.Name, row RecordRow) error {
	// A record of a namespace goes in with one statement, which checks the ID
	// and finds the namespace. When that statement stores nothing, the checks
	// below tell a used ID from a namespace that does not exist.
	if ns != audit.ServerScope {
		inserted, err := tx.InsertNewRecord(ctx, ns, row)
		if err != nil {
			return err
		}

		if inserted {
			return nil
		}
	}

	exists, err := tx.RecordExists(ctx, row.ID)
	if err != nil {
		return err
	}

	if exists {
		return fmt.Errorf("%w: the record ID %s is used", gate.ErrConflict, row.ID)
	}

	return tx.InsertRecord(ctx, ns, row)
}

// refusalKey joins the refusals of one principal and one access limit: it is
// the digest of the subject, the action, the change, the result, and the access
// limits that gave the refusal: those that matched or gave an error. A limit
// that was evaluated and refused nothing is not part of it, so two calls that
// different limits refused never share a record. Each part has its length in
// front, so two lists of parts never give one key.
func refusalKey(r gate.Record) string {
	var limits []string

	add := func(results []gate.PolicyResult) {
		for i := range results {
			if results[i].Matched || results[i].Error {
				limits = append(limits, results[i].Policy.String())
			}
		}
	}

	for i := range r.Units {
		add(r.Units[i].Gates)
	}

	if r.Access != nil {
		add(r.Access.Limits)
	}

	slices.Sort(limits)

	var b strings.Builder

	for _, part := range append([]string{r.Subject, r.Action, string(r.Change.Kind), r.Change.ID, string(r.Result)}, limits...) {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
	}

	sum := sha256.Sum256([]byte(b.String()))

	return hex.EncodeToString(sum[:])
}

// NoteRefusal implements gate.Records.
func (s *Records) NoteRefusal(
	ctx context.Context, r gate.Record, window time.Duration, fence namespace.Fence,
) (gate.RecordID, error) {
	if err := checkRecord(r, fence); err != nil {
		return "", err
	}

	key := refusalKey(r)

	var id gate.RecordID

	err := s.run.WriteRecord(ctx, r.Namespace, fence, func(tx Tx) error {
		found, ok, err := tx.FindRefusal(ctx, r.Namespace, key, r.At.Add(-window))
		if err != nil {
			return err
		}

		if ok {
			id, err = coalesce(ctx, tx, found, r)

			return err
		}

		r.Count = 1
		r.LastAt = r.At
		id = r.ID

		row, err := recordRow(r, key)
		if err != nil {
			return err
		}

		return insertRecord(ctx, tx, r.Namespace, row)
	})
	if err != nil {
		return "", err
	}

	return id, nil
}

// coalesce adds the refusal r to the stored record found.
func coalesce(ctx context.Context, tx Tx, found RecordRow, r gate.Record) (gate.RecordID, error) {
	stored, err := decodeRecord(found.Body)
	if err != nil {
		return "", err
	}

	stored.Count++
	stored.LastAt = r.At

	b, err := marshalRecord(&stored)
	if err != nil {
		return "", fmt.Errorf("encode record %s: %w", stored.ID, err)
	}

	found.Count = int64(stored.Count)
	found.LastAtMs = stored.LastAt.UnixMilli()
	found.Body = string(b)

	if err := tx.UpdateRefusal(ctx, found); err != nil {
		return "", err
	}

	return stored.ID, nil
}

// Get implements gate.Records.
func (s *Records) Get(ctx context.Context, ns namespace.Name, id gate.RecordID) (gate.Record, error) {
	var out gate.Record

	err := s.run.Read(ctx, func(tx Tx) error {
		body, ok, err := tx.Record(ctx, ns, string(id))
		if err != nil {
			return err
		}

		if !ok {
			return fmt.Errorf("%w: record %s of %s", gate.ErrNotFound, id, ns)
		}

		out, err = decodeRecord(body)

		return err
	})
	if err != nil {
		if errors.Is(err, gate.ErrNotFound) {
			return gate.Record{}, err
		}

		// A driver error is not a missing record: the caller must see that
		// the store did not answer.
		return gate.Record{}, fmt.Errorf("read record %s of %s: %w: %w", id, ns, gate.ErrUnavailable, err)
	}

	return out, nil
}

// ListByChange implements gate.Records.
func (s *Records) ListByChange(ctx context.Context, ns namespace.Name, change gate.ChangeRef) ([]gate.Record, error) {
	var out []gate.Record

	err := s.run.Read(ctx, func(tx Tx) error {
		bodies, err := tx.RecordsByChange(ctx, ns, string(change.Kind), change.ID)
		if err != nil {
			return err
		}

		out, err = decodeRecords(bodies)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// Query implements gate.Records.
func (s *Records) Query(ctx context.Context, ns namespace.Name, q gate.RecordQuery) ([]gate.Record, error) {
	if q.Limit < 1 || q.Limit > gate.MaxSimulateRecords {
		return nil, fmt.Errorf("%w: limit %d, give 1 to %d", gate.ErrInvalid, q.Limit, gate.MaxSimulateRecords)
	}

	var out []gate.Record

	err := s.run.Read(ctx, func(tx Tx) error {
		w := Window{Point: string(q.Point), From: q.From, To: q.To, Limit: q.Limit}

		bodies, err := tx.QueryRecords(ctx, ns, w)
		if err != nil {
			return err
		}

		out, err = decodeRecords(bodies)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// PruneExpired implements gate.Records.
func (s *Records) PruneExpired(
	ctx context.Context, ns namespace.Name, req gate.PruneRequest, fence namespace.Fence, e audit.Entry,
) ([]gate.RecordID, error) {
	// Defense in depth: NewPruneRequest checks the same bounds. This check
	// stays so that the zero value of the request, which no constructor made,
	// never reaches the delete.
	if req.Cutoff().IsZero() || req.Batch() < 1 || req.Batch() > gate.MaxPruneBatch {
		return nil, fmt.Errorf("%w: the prune request does not come from NewPruneRequest", gate.ErrInvalid)
	}

	// Defense in depth: the fence check below refuses a fence of another
	// namespace. A prune never reaches a record of the installation, so this
	// check refuses its scope before any transaction opens.
	if ns == "" || ns == audit.ServerScope {
		return nil, fmt.Errorf("%w: a prune needs the name of a namespace", gate.ErrInvalid)
	}

	if _, err := namespace.ParseName(ns.String()); err != nil {
		return nil, fmt.Errorf("%w: prune namespace: %w", gate.ErrInvalid, err)
	}

	if err := checkFenceOf(ns, fence); err != nil {
		return nil, err
	}

	var ids []string

	// The delete, its count and its audit entry share one transaction, so a
	// prune that leaves no entry cannot commit.
	err := s.run.WriteCounted(ctx, gate.NamespaceScope(ns), fence, e, func(tx Tx) (int64, error) {
		var perr error

		ids, perr = tx.PruneRecords(ctx, ns, string(gate.PointStateWrite), req.Cutoff(), req.Batch())

		return int64(len(ids)), perr
	})
	if err != nil {
		return nil, err
	}

	slices.Sort(ids)

	out := make([]gate.RecordID, len(ids))
	for i, id := range ids {
		out[i] = gate.RecordID(id)
	}

	return out, nil
}

// marshalRecord returns the JSON form of r. gate.Record is the wire form of
// the record, and its types carry their own JSON names.
func marshalRecord(r *gate.Record) ([]byte, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("encode record %s: %w", r.ID, err)
	}

	return b, nil
}

// unmarshalRecord reads the JSON form of a record into r.
func unmarshalRecord(b []byte, r *gate.Record) error {
	if err := json.Unmarshal(b, r); err != nil {
		return fmt.Errorf("decode record: %w", err)
	}

	return nil
}
