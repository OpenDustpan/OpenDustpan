package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ jobstore.UnstoredTx = (*jobTx)(nil)

// DurableClaimWindow implements jobstore.UnstoredTx.
func (t *jobTx) DurableClaimWindow(
	ctx context.Context, operation string,
) (jobstore.DurableClaimWindow, bool, error) {
	row, err := t.q.GetDurableOperationClaim(ctx, operation)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobstore.DurableClaimWindow{Token: 0, ExpiresAt: time.Time{}, Running: false}, false, nil
	}
	if err != nil {
		return jobstore.DurableClaimWindow{}, false, fmt.Errorf("read durable claim window: %w", err)
	}

	var expires time.Time
	if row.ClaimExpiresAtMs.Valid {
		expires = time.UnixMilli(row.ClaimExpiresAtMs.Int64).UTC()
	}

	return jobstore.DurableClaimWindow{
		Token:     row.ClaimToken,
		ExpiresAt: expires,
		Running:   row.State == "running",
	}, true, nil
}

// LauncherSessionForClaim implements jobstore.UnstoredTx.
func (t *jobTx) LauncherSessionForClaim(
	ctx context.Context, sessionID, operation string, token int64,
) (bool, error) {
	ok, err := t.q.LauncherSessionForClaim(ctx, db.LauncherSessionForClaimParams{
		SessionID: sessionID, OperationID: operation, Token: token,
	})
	if err != nil {
		return false, fmt.Errorf("check launcher session: %w", err)
	}

	return ok, nil
}

// GetJobUnstoredState implements jobstore.UnstoredTx.
func (t *jobTx) GetJobUnstoredState(
	ctx context.Context, ns namespace.Name, jobID job.ID, attempt, invocation string,
) (job.UnstoredReceipt, bool, error) {
	row, err := t.q.GetJobUnstoredState(ctx, db.GetJobUnstoredStateParams{
		Namespace: ns.String(), JobID: string(jobID), AttemptID: attempt, InvocationID: invocation,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		var none job.UnstoredReceipt

		return none, false, nil
	}
	if err != nil {
		return job.UnstoredReceipt{}, false, fmt.Errorf("read recovery file: %w", err)
	}

	out, convErr := unstoredReceiptOf(row)

	return out, convErr == nil, convErr
}

// ListJobUnstoredStates implements jobstore.UnstoredTx.
func (t *jobTx) ListJobUnstoredStates(
	ctx context.Context, ns namespace.Name, jobID job.ID,
) ([]job.UnstoredReceipt, error) {
	rows, err := t.q.ListJobUnstoredStates(ctx, db.ListJobUnstoredStatesParams{
		Namespace: ns.String(), JobID: string(jobID),
	})
	if err != nil {
		return nil, fmt.Errorf("list recovery files: %w", err)
	}

	out := make([]job.UnstoredReceipt, 0, len(rows))
	for i := range rows {
		rec, convErr := unstoredReceiptOf(rows[i])
		if convErr != nil {
			return nil, convErr
		}
		out = append(out, rec)
	}

	return out, nil
}

// InsertJobUnstoredState implements jobstore.UnstoredTx.
func (t *jobTx) InsertJobUnstoredState(ctx context.Context, r job.UnstoredReceipt) (bool, error) {
	params := db.InsertJobUnstoredStateParams{
		NamespaceID: r.NamespaceID.String(), JobID: string(r.Job), AttemptID: r.Attempt,
		InvocationID: r.Invocation, WorkspaceID: r.WorkspaceID, SessionID: r.SessionID, Step: r.Step,
		ClaimID: r.ClaimID, Timing: r.Timing, Result: r.Result, Reason: r.Reason,
		ItemKey: string(r.ItemKey), BlobKey: r.BlobKey, StoredMd5: r.StoredMD5,
		Sha256: r.SHA256, StoredVersionID: r.StoredVersionID, StoredBy: r.StoredBy,
		ReceivedAtMs: codec.Millis(r.ReceivedAt),
		StoredSize:   pgtype.Int8{Int64: 0, Valid: false},
		Size:         pgtype.Int8{Int64: 0, Valid: false},
		StoredAtMs:   pgtype.Int8{Int64: 0, Valid: false},
		ExpiresAtMs:  pgtype.Int8{Int64: 0, Valid: false},
	}
	if r.Size != nil {
		params.Size = pgtype.Int8{Int64: *r.Size, Valid: true}
	}
	if r.Result == job.UnstoredKept {
		params.StoredSize = pgtype.Int8{Int64: r.StoredSize, Valid: true}
		params.StoredAtMs = pgtype.Int8{Int64: codec.Millis(r.StoredAt), Valid: true}
	}
	if !r.ExpiresAt.IsZero() {
		params.ExpiresAtMs = pgtype.Int8{Int64: codec.Millis(r.ExpiresAt), Valid: true}
	}

	n, err := t.q.InsertJobUnstoredState(ctx, params)
	if err != nil {
		return false, fmt.Errorf("insert recovery file: %w", err)
	}

	return n == 1, nil
}

// unstoredReceiptOf converts the stored row of a recovery file.
func unstoredReceiptOf(row db.JobUnstoredState) (job.UnstoredReceipt, error) {
	nsID, blobKey, err := unstoredReceiptRefs(row)
	if err != nil {
		return job.UnstoredReceipt{}, err
	}
	out := unstoredReceiptBase(row, nsID, blobKey)
	fillUnstoredOptional(&out, row)
	if err := validateUnstoredReceiptRow(out); err != nil {
		return job.UnstoredReceipt{}, err
	}

	return out, nil
}

func unstoredReceiptRefs(row db.JobUnstoredState) (namespace.ID, string, error) {
	nsID, err := namespace.ParseID(row.NamespaceID)
	if err != nil {
		return namespace.ID(""), "", fmt.Errorf("%w: recovery file namespace ID", job.ErrInvalid)
	}
	blobKey := row.BlobKey
	if blobKey != "" {
		if _, err := blob.ParseKey(blobKey); err != nil {
			return namespace.ID(""), "", fmt.Errorf("%w: recovery file blob key", job.ErrInvalid)
		}
	}

	return nsID, blobKey, nil
}

func unstoredReceiptBase(row db.JobUnstoredState, nsID namespace.ID, blobKey string) job.UnstoredReceipt {
	return job.UnstoredReceipt{
		NamespaceID: nsID, Job: job.ID(row.JobID), Attempt: row.AttemptID, Invocation: row.InvocationID,
		WorkspaceID: row.WorkspaceID, SessionID: row.SessionID, Step: row.Step, ClaimID: row.ClaimID,
		Timing: row.Timing, Result: row.Result, Reason: row.Reason,
		ItemKey: secret.ItemKeyID(row.ItemKey), BlobKey: blobKey, StoredMD5: row.StoredMd5,
		SHA256: row.Sha256, ReceivedAt: time.UnixMilli(row.ReceivedAtMs).UTC(),
		StoredVersionID: row.StoredVersionID, StoredBy: row.StoredBy,
		StoredSize: 0, Size: nil, StoredAt: time.Time{}, ExpiresAt: time.Time{}, Reconciled: time.Time{},
	}
}

func fillUnstoredOptional(out *job.UnstoredReceipt, row db.JobUnstoredState) {
	if row.StoredSize.Valid {
		out.StoredSize = row.StoredSize.Int64
	}
	if row.Size.Valid {
		v := row.Size.Int64
		out.Size = &v
	}
	if row.StoredAtMs.Valid {
		out.StoredAt = time.UnixMilli(row.StoredAtMs.Int64).UTC()
	}
	if row.ExpiresAtMs.Valid {
		out.ExpiresAt = time.UnixMilli(row.ExpiresAtMs.Int64).UTC()
	}
	if row.ReconciledAtMs.Valid {
		out.Reconciled = time.UnixMilli(row.ReconciledAtMs.Int64).UTC()
	}
}

func validateUnstoredReceiptRow(out job.UnstoredReceipt) error {
	switch out.Result {
	case job.UnstoredKept:
		return validateKeptUnstoredReceipt(out)
	case job.UnstoredLost:
		return validateLostUnstoredReceipt(out)
	default:
		return fmt.Errorf("%w: recovery file result %q", job.ErrInvalid, out.Result)
	}
}

func validateKeptUnstoredReceipt(out job.UnstoredReceipt) error {
	if out.ItemKey == "" || out.BlobKey == "" || out.StoredSize <= 0 || !job.ValidMD5(out.StoredMD5) ||
		out.StoredAt.IsZero() {
		return fmt.Errorf("%w: incomplete kept recovery file", job.ErrInvalid)
	}
	if out.Timing != job.UnstoredTimely && out.Timing != job.UnstoredLate {
		return fmt.Errorf("%w: recovery file timing %q", job.ErrInvalid, out.Timing)
	}

	return nil
}

func validateLostUnstoredReceipt(out job.UnstoredReceipt) error {
	if out.Reason == "" || out.ItemKey != "" || out.BlobKey != "" || out.StoredSize != 0 || !out.StoredAt.IsZero() {
		return fmt.Errorf("%w: invalid lost recovery file", job.ErrInvalid)
	}
	if out.Timing != job.UnstoredTimely && out.Timing != job.UnstoredLate {
		return fmt.Errorf("%w: recovery file timing %q", job.ErrInvalid, out.Timing)
	}

	return nil
}
