package triggerstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/triggerlimit"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// checkLimits runs after the immutable fields of a replacement have been
// checked. A lowered limit never prevents an edit that adds no row or edge.
func checkLimits(ctx context.Context, tx PutTx, tr trigger.Trigger, old *trigger.Trigger) error {
	values, err := tx.Limits(ctx)
	if err != nil {
		return fmt.Errorf("read caps: %w", err)
	}
	unitLimit, err := readLimit(values, triggerlimit.UnitKey, triggerlimit.UnitDefault)
	if err != nil {
		return err
	}
	sourceLimit, err := readLimit(values, triggerlimit.SourceKey, triggerlimit.SourceDefault)
	if err != nil {
		return err
	}

	if old == nil {
		count, countErr := tx.CountUnit(ctx, tr.Unit)
		if countErr != nil {
			return fmt.Errorf("count triggers: %w", countErr)
		}
		if count >= int64(unitLimit) {
			return &trigger.LimitError{Followers: false, Limit: unitLimit}
		}
	}
	if tr.Kind != trigger.KindFollows || (old != nil && old.Source == tr.Source) {
		return nil
	}

	count, err := tx.CountFollowers(ctx, tr.Source)
	if err != nil {
		return fmt.Errorf("count followers: %w", err)
	}
	if count >= int64(sourceLimit) {
		return &trigger.LimitError{Followers: true, Limit: sourceLimit}
	}
	return nil
}

func readLimit(values map[string]string, key string, fallback int) (int, error) {
	raw, ok := values[key]
	if !ok {
		return fallback, nil
	}
	n, err := triggerlimit.Parse(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid stored %s: %w", key, err)
	}
	return n, nil
}
