package jobstore

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// MarkAgain writes the time of a past redaction on a restored log or plan.
// The current log may have been replaced after the backup, so the rules of
// a new redaction do not apply.
func MarkAgain(ctx context.Context, tx Tx, r *history.Redaction) error {
	if r.Item.Kind != secret.ItemKindJobLog && r.Item.Kind != secret.ItemKindPlan {
		return nil
	}

	var none audit.Entry

	in := RedactInput{
		Redaction: *r, Entry: none, Targets: nil,
		Fence: namespace.Fence{Namespace: r.Item.Unit.Namespace, FailoverVersion: 0},
	}

	target, err := redactTargetOf(ctx, tx, &in)
	if errors.Is(err, history.ErrItemNotFound) || errors.Is(err, ErrDamaged) {
		return nil
	}

	if err != nil {
		return err
	}

	return target.Mark()
}
