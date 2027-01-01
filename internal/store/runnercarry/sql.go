package runnercarry

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/backup"
)

// Database runs the SQL text of this package in the transaction of the swap.
// The placeholder of each text is "?". An adapter whose driver uses another
// placeholder replaces it.
type Database interface {
	// Run runs a statement.
	Run(ctx context.Context, text string, args ...any) error
	// Read runs a query and calls row for each row, with the scan of the row.
	Read(ctx context.Context, text string, row func(scan func(dest ...any) error) error, args ...any) error
}

// Schemas are the schemas of the swap, quoted for the dialect. An adapter
// takes them from its own names, never from the backup.
type Schemas struct {
	// Restored holds the rows of the backup, which the swap makes live.
	Restored string
	// Before holds the data before the swap.
	Before string
	// Control holds the table of the restores of this installation.
	Control string
}

// Apply reads the runners and the join tokens of both sides, decides the
// changes and writes them into s.Restored. It returns the plan, so the
// adapter can append one audit entry for each change. nowMs is the time of
// the database.
func Apply(ctx context.Context, db Database, s Schemas, nowMs int64) (Plan, error) {
	in, err := read(ctx, db, s, nowMs)
	if err != nil {
		return Plan{}, err
	}

	plan := Decide(in)

	if err := write(ctx, db, s, plan); err != nil {
		return Plan{}, err
	}

	return plan, nil
}

// read returns the input of the decision.
func read(ctx context.Context, db Database, s Schemas, nowMs int64) (Input, error) {
	in := Input{Runners: nil, Tokens: nil, Fresh: false, NowMs: nowMs}

	// The key before the swap wins with no look at the creation times: they
	// come from the clocks of the servers, and a clock can be wrong.
	runners := "SELECT r.id, r.pool_id, CASE WHEN b.id IS NULL THEN 0 ELSE 1 END, COALESCE(b.retired_at_ms, 0)," +
		" CASE WHEN b.key_public <> r.key_public THEN 1 ELSE 0 END," +
		" CASE WHEN b.draining AND NOT r.draining THEN 1 ELSE 0 END" +
		" FROM " + s.Restored + ".runners r LEFT JOIN " + s.Before + ".runners b ON b.id = r.id" +
		" WHERE r.retired_at_ms = 0 ORDER BY r.id"

	err := db.Read(ctx, runners, func(scan func(dest ...any) error) error {
		var (
			r                     Runner
			held, newKey, drained int64
		)

		if err := scan(&r.ID, &r.Pool, &held, &r.RetiredAtMs, &newKey, &drained); err != nil {
			return err
		}

		r.Held, r.NewKey, r.Drained = held != 0, newKey != 0, drained != 0
		in.Runners = append(in.Runners, r)

		return nil
	})
	if err != nil {
		return Input{}, fmt.Errorf("read the restored runners: %w", err)
	}

	// An expired join token is in the list too: the check of a join reads the
	// clock of a server, which can be behind the clock of the database.
	tokens := "SELECT r.id, r.pool_id, r.expires_at_ms, CASE WHEN b.id IS NULL THEN 0 ELSE 1 END, COALESCE(b.used_at_ms, 0)," +
		" COALESCE(b.used_by, ''), COALESCE(b.revoked_at_ms, 0)" +
		" FROM " + s.Restored + ".runner_join_tokens r LEFT JOIN " + s.Before + ".runner_join_tokens b ON b.id = r.id" +
		" WHERE r.used_at_ms = 0 AND r.revoked_at_ms = 0 ORDER BY r.id"

	err = db.Read(ctx, tokens, func(scan func(dest ...any) error) error {
		var (
			t    Token
			held int64
		)

		scanErr := scan(&t.ID, &t.Pool, &t.ExpiresAtMs, &held, &t.UsedAtMs, &t.UsedBy, &t.RevokedAtMs)
		if scanErr != nil {
			return scanErr
		}

		t.Held = held != 0
		in.Tokens = append(in.Tokens, t)

		return nil
	})
	if err != nil {
		return Input{}, fmt.Errorf("read the restored join tokens: %w", err)
	}

	in.Fresh, err = Fresh(ctx, db, s)
	if err != nil {
		return Input{}, err
	}

	return in, nil
}

// Fresh reports whether the installation before the swap never held a
// namespace: it holds none, and no earlier restore swapped its data. Each step
// of a swap that treats an empty installation in its own way uses this rule. The
// second condition covers a restore of a backup with no namespace, which would
// make an installation with a history look empty.
//
// The mark of a swap is the result of the swap step of the restore. The swap
// transaction writes it, so it exists exactly when the swap committed, also
// for a restore that failed later. A check-only restore records the step with
// no result. A restore that failed before its swap, also after several tries,
// has no such result, so a new try into a new server stays a restore into an
// empty installation.
//
// A restore that tried its swap and whose operation is missing has no readable
// mark. It counts as a swap.
func Fresh(ctx context.Context, db Database, s Schemas) (bool, error) {
	var held int64

	operations := " FROM " + s.Before + ".durable_operations o"
	history := "SELECT (SELECT COUNT(*) FROM " + s.Before + ".namespaces) +" +
		" (SELECT COUNT(*)" + operations + " JOIN " + s.Before + ".durable_steps t ON t.operation_id = o.id" +
		" WHERE o.kind = ? AND t.name = ? AND LENGTH(t.result) > 0) +" +
		" (SELECT COUNT(*) FROM " + s.Control + ".restores r WHERE r.swap_tries > 0 AND NOT EXISTS" +
		" (SELECT 1" + operations + " WHERE o.kind = ? AND o.start_key = CAST(? AS TEXT) || r.id))"

	err := db.Read(ctx, history, func(scan func(dest ...any) error) error {
		return scan(&held)
	}, string(backup.RestoreOperationKind), backup.RestoreStepSwap, string(backup.RestoreOperationKind),
		backup.RestoreOperationKeyPrefix)
	if err != nil {
		return false, fmt.Errorf("read the history of the installation: %w", err)
	}

	return held == 0, nil
}

// write writes plan into the restored rows. Each statement only ends a
// row that is still active, drains a runner, or copies the key of a row
// before the swap.
func write(ctx context.Context, db Database, s Schemas, plan Plan) error {
	retire := "UPDATE " + s.Restored + ".runners SET retired_at_ms = ? WHERE id = ? AND retired_at_ms = 0"
	// The retire of a runner ends its live claims too.
	release := "UPDATE " + s.Restored + ".durable_operations SET claim_owner = NULL, claim_expires_at_ms = 0" +
		" WHERE state = 'running' AND claim_owner = ?"

	for _, r := range plan.Retire {
		if err := db.Run(ctx, retire, r.AtMs, r.ID); err != nil {
			return fmt.Errorf("retire restored runner %s: %w", r.ID, err)
		}

		if err := db.Run(ctx, release, r.ID); err != nil {
			return fmt.Errorf("release the claims of restored runner %s: %w", r.ID, err)
		}
	}

	// A join again gives the runner a new key and states its kind, isolation
	// and labels again, so these columns go with the key.
	rekey := "UPDATE " + s.Restored + ".runners AS r SET kind = b.kind, isolation = b.isolation, labels = b.labels," +
		" release = b.release, key_public = b.key_public, key_created_at_ms = b.key_created_at_ms," +
		" previous_key_public = b.previous_key_public, previous_key_created_at_ms = b.previous_key_created_at_ms," +
		" rotated_at_ms = b.rotated_at_ms, joined_with = b.joined_with" +
		" FROM " + s.Before + ".runners AS b WHERE b.id = r.id AND r.id = ?"

	for _, id := range plan.Rekey {
		if err := db.Run(ctx, rekey, id); err != nil {
			return fmt.Errorf("keep the key of restored runner %s: %w", id, err)
		}
	}

	drain := "UPDATE " + s.Restored + ".runners SET draining = TRUE WHERE id = ?"

	for _, id := range plan.Drain {
		if err := db.Run(ctx, drain, id); err != nil {
			return fmt.Errorf("keep restored runner %s drained: %w", id, err)
		}
	}

	end := "UPDATE " + s.Restored + ".runner_join_tokens SET used_at_ms = ?, used_by = ?, revoked_at_ms = ?" +
		" WHERE id = ? AND used_at_ms = 0 AND revoked_at_ms = 0"

	for _, e := range plan.End {
		if err := db.Run(ctx, end, e.UsedAtMs, e.UsedBy, e.RevokedAtMs, e.ID); err != nil {
			return fmt.Errorf("end restored join token %s: %w", e.ID, err)
		}
	}

	return nil
}
