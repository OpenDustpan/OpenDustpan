package profile

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// Labels reads the labels of a profile, in key order. It needs profile:read.
func (s *Service) Labels(ctx context.Context, a *Actor, t Target) (Profile, []Label, error) {
	p, err := s.Get(ctx, a, t)
	if err != nil {
		return Profile{}, nil, err
	}

	labels, err := s.store.Labels(ctx, t.Namespace, p.ID)
	if err != nil {
		return Profile{}, nil, fmt.Errorf("read labels of %s: %w", p.Name, err)
	}

	return p, labels, nil
}

// LabelKeys reads each label key of the live profiles of ns with its values.
// It needs profile:read on the namespace. It leaves out the labels of each profile whose
// read an access limit refuses the caller.
func (s *Service) LabelKeys(ctx context.Context, a *Actor, ns namespace.Name) ([]LabelKey, error) {
	if err := s.require(ctx, a, ns, identity.ActionProfileRead); err != nil {
		return nil, err
	}

	if gate.LimitsExist(ctx, s.authz) {
		keys, err := s.unlimitedLabelKeys(ctx, a, ns)
		if err != nil {
			return nil, fmt.Errorf("read label keys of %s: %w", ns, err)
		}

		return keys, nil
	}

	keys, err := s.store.LabelKeys(ctx, ns)
	if err != nil {
		return nil, fmt.Errorf("read label keys of %s: %w", ns, err)
	}

	return keys, nil
}

// UpdateLabels applies patch to the labels of a profile, as a JSON Merge
// Patch does: a key with a value sets the label, and a key with nil removes
// it. It needs profile:write only: a label grants nothing and changes no
// document. A patch that changes nothing writes no entry. The reason of the
// audit entry is a.By.Reason. Each change writes an audit entry with each
// label before and after, and sends the notification profile.label-changed.
func (s *Service) UpdateLabels(
	ctx context.Context, a *Actor, t Target, patch map[string]*string,
) (Profile, []Label, error) {
	p, err := s.findAuthorized(ctx, a, t, identity.ActionProfileWrite)
	if err != nil {
		return Profile{}, nil, err
	}

	if patchErr := checkLabelPatch(patch, a.By.Reason); patchErr != nil {
		return Profile{}, nil, patchErr
	}

	before, err := s.store.Labels(ctx, t.Namespace, p.ID)
	if err != nil {
		return Profile{}, nil, fmt.Errorf("read labels of %s: %w", p.Name, err)
	}

	after := applyLabelPatch(before, patch)

	// Defense in depth: the store checks the labels too; this check stays
	// so that the service answers before the write, and does not rely on the
	// store.
	if checkErr := CheckLabels(after); checkErr != nil {
		return Profile{}, nil, checkErr
	}

	changes := labelChanges(before, after)
	if len(changes) == 0 {
		return p, before, nil
	}

	change := LabelChange{Namespace: p.Namespace, Profile: p.ID, Before: before, After: after}
	if writeErr := s.writeLabels(ctx, a, p, change, changes); writeErr != nil {
		return Profile{}, nil, writeErr
	}

	return p, after, nil
}

// maxLabelPatchKeys is the largest number of keys of one label patch: each
// label of a full profile removed and as many set.
const maxLabelPatchKeys = 2 * MaxLabels

// checkLabelPatch refuses a patch with a key that breaks the label rules, more
// keys than a profile can hold, or a reason that is not valid. It
// returns ErrInvalid.
func checkLabelPatch(patch map[string]*string, reason string) error {
	if len(patch) > maxLabelPatchKeys {
		return fmt.Errorf("%w: a patch names at most %d label keys", ErrInvalid, maxLabelPatchKeys)
	}

	// The check of each value is CheckLabels on the labels after the patch.
	// A key with null is checked here, because the labels after hold it no
	// more.
	for k := range patch {
		if !inventory.ValidLabelKey(k) {
			return fmt.Errorf("%w: label key %q must have 1 to %d letters, digits and . _ : / -", ErrInvalid, k,
				inventory.MaxLabelKeyLen)
		}
	}

	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

// applyLabelPatch returns the labels of before with patch applied, in key
// order.
func applyLabelPatch(before []Label, patch map[string]*string) []Label {
	m := make(map[string]string, len(before)+len(patch))
	for _, l := range before {
		m[l.Key] = l.Value
	}

	for k, v := range patch {
		if v == nil {
			delete(m, k)

			continue
		}

		m[k] = *v
	}

	out := make([]Label, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, Label{Key: k, Value: m[k]})
	}

	return out
}

// labelChanges returns the audit change of each label that differs between
// before and after, in key order: no old value for a new label, and an empty
// new value with the old value for a removed label.
func labelChanges(before, after []Label) []audit.Change {
	old := make(map[string]string, len(before))
	for _, l := range before {
		old[l.Key] = l.Value
	}

	now := make(map[string]string, len(after))
	for _, l := range after {
		now[l.Key] = l.Value
	}

	union := maps.Clone(old)
	maps.Copy(union, now)

	var out []audit.Change

	for _, k := range slices.Sorted(maps.Keys(union)) {
		was, had := old[k]
		is, has := now[k]

		if had == has && was == is {
			continue
		}

		c := audit.Change{Key: "label " + k, Old: nil, New: is, Layer: "", TakesEffect: ""}
		if had {
			c.Old = &was
		}

		out = append(out, c)
	}

	return out
}

// writeLabels stores the label change c of p with its audit entry, and sends
// the notification.
func (s *Service) writeLabels(ctx context.Context, a *Actor, p Profile, c LabelChange, changes []audit.Change) error {
	fence, err := s.fence(ctx, p.Namespace)
	if err != nil {
		return err
	}

	e := s.entry(a, record{
		ns: p.Namespace, action: identity.ActionProfileWrite, id: p.ID, name: p.Name, rev: 0,
		kind: audit.KindChange, reason: a.By.Reason,
	})
	e.Changes = append(e.Changes, changes...)

	if err = s.store.SetLabels(ctx, c, fence, []audit.Entry{e}); err != nil {
		return fmt.Errorf("set labels of %s: %w", p.Name, err)
	}

	keys := make([]string, 0, len(changes))
	for _, ch := range changes {
		keys = append(keys, strings.TrimPrefix(ch.Key, "label "))
	}

	at := s.now().UTC()

	s.notify(ctx, &notice{
		typ: notify.ProfileLabelChanged, p: p, subject: a.Principal.Subject,
		summary: "The labels " + strings.Join(keys, ", ") + " of profile " + string(p.Name) + " in namespace " +
			p.Namespace.String() + " changed.",
		dedupe: strings.Join(keys, ",") + ":" + at.Format("20060102T150405.000000000Z"),
		attrs:  map[string]string{"keys": strings.Join(keys, ",")},
	})

	return nil
}
