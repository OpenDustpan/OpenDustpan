package profile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// labelPageSize is the number of profiles of one read of unlimitedLabelKeys.
const labelPageSize = 200

// unlimited reports whether no access limit refuses the caller the read of the profile
// id. The check of a list on the namespace does not ask for a limit that names one
// profile. A limit that the server cannot read is an error, never an allow.
func (s *Service) unlimited(ctx context.Context, a *Actor, ns namespace.Name, id ID) (bool, error) {
	obj, err := ObjectOf(ns, id)
	if err != nil {
		return false, err
	}

	err = gate.ProbeLimits(ctx, s.authz, a.Principal, identity.ActionProfileRead, obj)
	if errors.Is(err, identity.ErrDenied) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("access limits of the profile %s: %w", id, err)
	}

	return true, nil
}

// unlimitedRows returns the first limit rows of read that keep allows, and whether read
// has one more such row. read returns the next page of rows on each call, and whether a
// later page exists. So a page is full, and its cursor names only a row that it shows.
func unlimitedRows[T any](limit int, read func() ([]T, bool, error), keep func(*T) (bool, error)) ([]T, bool, error) {
	out := []T{}

	for more := true; more; {
		rows, later, err := read()
		if err != nil {
			return nil, false, err
		}

		more = later

		for i := range rows {
			free, err := keep(&rows[i])
			if err != nil {
				return nil, false, err
			}

			if free && len(out) == limit {
				return out, true, nil
			}

			if free {
				out = append(out, rows[i])
			}
		}
	}

	return out, false, nil
}

// unlimitedPage reads the page of q with no profile whose read an access limit refuses
// the caller.
func (s *Service) unlimitedPage(ctx context.Context, a *Actor, q Filter) (Page, error) {
	rows, more, err := unlimitedRows(q.Limit, func() ([]Profile, bool, error) {
		page, err := s.store.List(ctx, q)
		q.After = page.Next

		return page.Profiles, page.Next != "", err
	}, func(p *Profile) (bool, error) { return s.unlimited(ctx, a, q.Namespace, p.ID) })
	if err != nil {
		return Page{}, err
	}

	page := Page{Profiles: rows, Next: ""}
	if more {
		page.Next = rows[len(rows)-1].Name
	}

	return page, nil
}

// unlimitedDeleted reads the page of q with no deleted profile whose read an access
// limit refuses the caller.
func (s *Service) unlimitedDeleted(ctx context.Context, a *Actor, q DeletedFilter) (DeletedPage, error) {
	rows, more, err := unlimitedRows(q.Limit, func() ([]Deleted, bool, error) {
		page, err := s.store.ListDeleted(ctx, q)
		if page.Next != nil {
			q.After = *page.Next
		}

		return page.Profiles, page.Next != nil, err
	}, func(d *Deleted) (bool, error) { return s.unlimited(ctx, a, q.Namespace, d.ID) })
	if err != nil {
		return DeletedPage{}, err
	}

	page := DeletedPage{Profiles: rows, Next: nil}
	if more {
		last := &rows[len(rows)-1]
		page.Next = &DeletedCursor{Name: last.Name, ID: last.ID}
	}

	return page, nil
}

// unlimitedLabelKeys reads the label keys of the live profiles of ns, each with its
// values, from the labels of each profile whose read no access limit refuses the caller.
func (s *Service) unlimitedLabelKeys(ctx context.Context, a *Actor, ns namespace.Name) ([]LabelKey, error) {
	values := map[string][]string{}
	q := Filter{Namespace: ns, Folder: "", After: "", Limit: labelPageSize}

	for {
		page, err := s.unlimitedPage(ctx, a, q)
		if err != nil {
			return nil, err
		}

		if err := s.addLabels(ctx, ns, page.Profiles, values); err != nil {
			return nil, err
		}

		if page.Next == "" {
			return sortedLabelKeys(values), nil
		}

		q.After = page.Next
	}
}

// addLabels adds the labels of each profile of ps to values, by key.
func (s *Service) addLabels(ctx context.Context, ns namespace.Name, ps []Profile, values map[string][]string) error {
	for i := range ps {
		labels, err := s.store.Labels(ctx, ns, ps[i].ID)
		// A profile that a delete removed after the read of the page has no labels
		// in the namespace any more.
		if errors.Is(err, ErrNotFound) {
			continue
		}

		if err != nil {
			return fmt.Errorf("read labels of %s: %w", ps[i].Name, err)
		}

		for _, l := range labels {
			values[l.Key] = append(values[l.Key], l.Value)
		}
	}

	return nil
}

// sortedLabelKeys returns values in key order, with each value one time and in order.
func sortedLabelKeys(values map[string][]string) []LabelKey {
	out := make([]LabelKey, 0, len(values))

	for key, vals := range values {
		slices.Sort(vals)
		out = append(out, LabelKey{Key: key, Values: slices.Compact(vals)})
	}

	slices.SortFunc(out, func(a, b LabelKey) int { return strings.Compare(a.Key, b.Key) })

	return out
}
