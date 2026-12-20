package sqlite

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profileLabels reads the labels of the profile id, in key order.
func profileLabels(ctx context.Context, q *db.Queries, nsID string, id profile.ID) ([]profile.Label, error) {
	rows, err := q.ListProfileLabels(ctx, db.ListProfileLabelsParams{NamespaceID: nsID, ProfileID: string(id)})
	if err != nil {
		return nil, fmt.Errorf("select profile labels: %w", err)
	}

	out := make([]profile.Label, 0, len(rows))
	for _, row := range rows {
		out = append(out, profile.Label{Key: row.LabelKey, Value: row.LabelValue})
	}

	// Defense in depth: the service and the write of this store check the
	// labels, and the schema checks their length. A restored row comes from
	// outside the process and skips those checks, so the read checks the
	// labels again and fails closed.
	if err := profile.CheckLabels(out); err != nil {
		return nil, fmt.Errorf("stored labels of profile %s: %w", id, err)
	}

	return out, nil
}

// Labels implements profile.Store.
func (p *Profiles) Labels(ctx context.Context, ns namespace.Name, id profile.ID) ([]profile.Label, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var out []profile.Label

	err := p.store.inReadTx(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if err != nil {
			return err
		}

		if _, err = liveProfile(ctx, q, nsID, id); err != nil {
			return err
		}

		out, err = profileLabels(ctx, q, nsID, id)

		return err
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// SetLabels implements profile.Store.
//
// Defense in depth: the service checks the labels too; the checks here stay
// so that a new caller cannot write labels that the service would refuse, and
// do not rely on the service.
func (p *Profiles) SetLabels(
	ctx context.Context, c profile.LabelChange, fence namespace.Fence, e []audit.Entry,
) error {
	if err := c.Check(); err != nil {
		return err
	}

	if c.Namespace != fence.Namespace {
		return fmt.Errorf("%w: the label change names namespace %q, the fence names %q", profile.ErrInvalid,
			c.Namespace, fence.Namespace)
	}

	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var written profile.Written

	return p.inAuditedTx(ctx, fence, e, &written, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, c.Namespace)
		if err != nil {
			return err
		}

		row, err := liveProfile(ctx, q, nsID, c.Profile)
		if err != nil {
			return err
		}

		current, err := profileLabels(ctx, q, nsID, c.Profile)
		if err != nil {
			return err
		}

		if !sameLabels(current, c.Before) {
			return fmt.Errorf("%w: the labels of the profile changed: read them again", profile.ErrConflict)
		}

		if writeErr := writeLabels(ctx, q, nsID, c); writeErr != nil {
			return writeErr
		}

		written.Profile = codec.ProfileFromRow(c.Namespace, codec.ProfileRow(row))
		written.Labels = slices.Clone(c.After)

		return nil
	})
}

// sameLabels reports whether a and b hold the same labels in the same order.
// No labels and an empty list are the same.
func sameLabels(a, b []profile.Label) bool {
	return len(a) == len(b) && (len(a) == 0 || slices.Equal(a, b))
}

// writeLabels replaces the labels of the profile of c with c.After.
func writeLabels(ctx context.Context, q *db.Queries, nsID string, c profile.LabelChange) error {
	err := q.DeleteProfileLabels(ctx, db.DeleteProfileLabelsParams{NamespaceID: nsID, ProfileID: string(c.Profile)})
	if err != nil {
		return fmt.Errorf("delete profile labels: %w", err)
	}

	for _, l := range c.After {
		err = q.InsertProfileLabel(ctx, db.InsertProfileLabelParams{
			NamespaceID: nsID, ProfileID: string(c.Profile), LabelKey: l.Key, LabelValue: l.Value,
		})
		if err != nil {
			return fmt.Errorf("insert profile label: %w", err)
		}
	}

	return nil
}

// LabelKeys implements profile.Store.
func (p *Profiles) LabelKeys(ctx context.Context, ns namespace.Name) ([]profile.LabelKey, error) {
	p.store.mu.RLock()
	defer p.store.mu.RUnlock()

	var out []profile.LabelKey

	err := p.store.inReadTx(ctx, func(q *db.Queries) error {
		nsID, err := profileNamespaceID(ctx, q, ns)
		if errors.Is(err, profile.ErrNotFound) {
			return nil
		}

		if err != nil {
			return err
		}

		rows, err := q.ListProfileLabelValues(ctx, nsID)
		if err != nil {
			return fmt.Errorf("select profile label values: %w", err)
		}

		for _, row := range rows {
			if out, err = appendLabelKey(out, ns, row.LabelKey, row.LabelValue); err != nil {
				return err
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// appendLabelKey adds the stored label key=value of the namespace ns to out,
// which holds the keys in order with their values.
func appendLabelKey(out []profile.LabelKey, ns namespace.Name, key, value string) ([]profile.LabelKey, error) {
	// Defense in depth: as in profileLabels, a restored row skips the checks
	// of the write, so the read checks each label again and fails closed.
	if err := profile.CheckLabels([]profile.Label{{Key: key, Value: value}}); err != nil {
		return nil, fmt.Errorf("stored label of namespace %s: %w", ns, err)
	}

	if n := len(out); n > 0 && out[n-1].Key == key {
		out[n-1].Values = append(out[n-1].Values, value)

		return out, nil
	}

	return append(out, profile.LabelKey{Key: key, Values: []string{value}}), nil
}
