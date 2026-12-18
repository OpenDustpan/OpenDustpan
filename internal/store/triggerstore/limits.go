package triggerstore

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/triggerlimit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// checkLimits runs after the immutable fields of a replacement have been
// checked. A lowered limit never prevents an edit that adds no row or edge.
func checkLimits(ctx context.Context, tx PutTx, tr trigger.Trigger, old *trigger.Trigger) error {
	limits, err := readLimits(ctx, tx)
	if err != nil {
		return err
	}

	unitLimit, sourceLimit := limits.unit, limits.source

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

// LimitTx reads the trigger limits and the counts. The fenced write
// transaction of a save and the read of trigger.LimitReader use the same
// queries.
type LimitTx interface {
	Limits(ctx context.Context) (map[string]string, error)
	CountUnit(ctx context.Context, unit graph.Unit) (int64, error)
	CountFollowers(ctx context.Context, source graph.Unit) (int64, error)
}

// ReadUsage implements trigger.LimitReader over tx for both SQL adapters. It
// checks unit and source before any read: a source in another namespace than
// unit is ErrInvalid, because a follows trigger follows a unit of its own
// namespace.
func ReadUsage(ctx context.Context, tx LimitTx, unit, source graph.Unit) (trigger.LimitUsage, error) {
	if err := CheckUnit(unit); err != nil {
		return trigger.LimitUsage{}, err
	}

	zero := graph.Unit{Namespace: "", Tool: "", ID: ""}
	if source != zero {
		if err := CheckUnit(source); err != nil {
			return trigger.LimitUsage{}, err
		}

		if source.Namespace != unit.Namespace {
			return trigger.LimitUsage{}, fmt.Errorf("%w: a source is a unit of the namespace of the trigger",
				trigger.ErrInvalid)
		}
	}

	limits, err := readLimits(ctx, tx)
	if err != nil {
		return trigger.LimitUsage{}, err
	}

	unitCount, err := tx.CountUnit(ctx, unit)
	if err != nil {
		return trigger.LimitUsage{}, fmt.Errorf("count triggers: %w", err)
	}

	var sourceCount int64

	if source != zero {
		sourceCount, err = tx.CountFollowers(ctx, source)
		if err != nil {
			return trigger.LimitUsage{}, fmt.Errorf("count followers: %w", err)
		}
	}

	return trigger.LimitUsage{
		UnitLimit: limits.unit, UnitCount: unitCount, SourceLimit: limits.source, SourceCount: sourceCount,
	}, nil
}

// effective holds both effective trigger limits.
type effective struct {
	unit   int
	source int
}

// readLimits reads both effective limits in one statement. A stored value
// that is not a positive whole number fails the read.
func readLimits(ctx context.Context, tx LimitTx) (effective, error) {
	values, err := tx.Limits(ctx)
	if err != nil {
		return effective{unit: 0, source: 0}, fmt.Errorf("read caps: %w", err)
	}

	unitLimit, err := readLimit(values, triggerlimit.UnitKey, triggerlimit.UnitDefault)
	if err != nil {
		return effective{unit: 0, source: 0}, err
	}

	sourceLimit, err := readLimit(values, triggerlimit.SourceKey, triggerlimit.SourceDefault)
	if err != nil {
		return effective{unit: 0, source: 0}, err
	}

	return effective{unit: unitLimit, source: sourceLimit}, nil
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
