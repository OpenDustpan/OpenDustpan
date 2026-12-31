package inventory

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// maxStateFilters is the largest number of state query values in one request.
// The count is of the raw values, before the removal of duplicates.
const maxStateFilters = 9

var (
	errLabelFormat        = errors.New("use key=value")
	errLabelKey           = errors.New("the key has 1 to 128 characters: letters, digits and . _ : / -")
	errLabelValue         = errors.New("the value has at most 256 characters: letters, digits and . _ : / -")
	errReferenceFormat    = errors.New("use a unit reference, for example pulumi:acme/web/prod")
	errReferenceNamespace = errors.New("the reference must name the namespace of the path")
)

// labelFilter is one key and value that a unit must have.
type labelFilter struct {
	key   string
	value string
}

// unitFilter holds the filters of a unit list. A unit matches when it has
// each label, when its reference is one of the references if the filter names
// any, and when it has any of the states if the filter names any.
type unitFilter struct {
	// references maps the string form of each unit reference to the unit. A
	// reference that does not parse maps to the zero unit, which selects
	// nothing.
	references map[string]coreinventory.UnitName
	states     map[coreinventory.State]struct{}
	labels     []labelFilter
}

// active reports whether the filter selects anything.
func (f unitFilter) active() bool {
	return len(f.labels) > 0 || f.references != nil || f.states != nil
}

// wantsNotStored reports whether the filter asks for state-not-stored.
func (f unitFilter) wantsNotStored() bool {
	_, ok := f.states[coreinventory.StateNotStored]

	return ok
}

// matches reports whether the unit e, with the authorization object uobj and
// the checked open hold answers holds, passes the filter.
func (f unitFilter) matches(e coreinventory.Entry, uobj identity.Object, holds map[string]bool) bool {
	if f.references != nil {
		if _, ok := f.references[uobj.String()]; !ok {
			return false
		}
	}

	if f.states != nil && !hasAnyState(e, f.states, holds) {
		return false
	}

	for _, want := range f.labels {
		if got, ok := e.Labels[want.key]; !ok || got != want.value {
			return false
		}
	}

	return true
}

// query returns the store query of the filter in the namespace ns, from the
// first unit. The store applies the same filters as matches.
func (f unitFilter) query(ns namespace.Name) coreinventory.UnitQuery {
	q := coreinventory.UnitQuery{
		Namespace:      ns,
		After:          "",
		Labels:         make([]coreinventory.UnitLabel, 0, len(f.labels)),
		Units:          make([]coreinventory.UnitName, 0, len(f.references)),
		States:         make([]coreinventory.State, 0, len(f.states)),
		Limit:          0,
		RestrictUnits:  f.references != nil,
		RestrictStates: f.states != nil,
	}

	for _, l := range f.labels {
		q.Labels = append(q.Labels, coreinventory.UnitLabel{Key: l.key, Value: l.value})
	}

	for _, u := range f.references {
		if u != (coreinventory.UnitName{Tool: "", Name: ""}) {
			q.Units = append(q.Units, u)
		}
	}

	for s := range f.states {
		q.States = append(q.States, s)
	}

	return q
}

// unitNameOf returns the tool and the unit name of the unit reference obj.
func unitNameOf(obj identity.Object) coreinventory.UnitName {
	return coreinventory.UnitName{Tool: obj.Tool(), Name: obj.UnitName()}
}

// hasAnyState reports whether the unit e has one of the states in want. It
// uses the derivation of the entry, the one that the response uses, and the
// checked open hold answer for state-not-stored.
func hasAnyState(e coreinventory.Entry, want map[coreinventory.State]struct{}, holds map[string]bool) bool {
	for s := range want {
		if s == coreinventory.StateNotStored {
			if holds[e.UnitID] {
				return true
			}

			continue
		}
		if e.HasState(s) {
			return true
		}
	}

	return false
}

// parseUnitFilter reads the label and reference query values of a unit list
// in the namespace ns. Each label value is key=value. Each reference value is
// a unit reference in ns. A bad value answers 400.
func parseUnitFilter(r *http.Request, ns namespace.Name) (unitFilter, error) {
	var f unitFilter

	query := queryOf(r)
	if query.Err() != nil {
		return unitFilter{}, fmt.Errorf("%w: the query string is not valid", errInvalidQuery)
	}

	rawLabels := query.All("label")
	if len(rawLabels) > coreinventory.MaxLabelFilters {
		return unitFilter{}, fmt.Errorf(
			"%w: send at most %d label query values", errInvalidQuery, coreinventory.MaxLabelFilters,
		)
	}

	for i, raw := range rawLabels {
		pair, err := parseLabelFilter(raw)
		if err != nil {
			return unitFilter{}, fmt.Errorf("%w: label query value %d: %w", errInvalidQuery, i+1, err)
		}

		f.labels = append(f.labels, pair)
	}

	rawRefs := query.All("reference")
	if len(rawRefs) > coreinventory.MaxReferenceFilters {
		return unitFilter{}, fmt.Errorf(
			"%w: send at most %d reference query values", errInvalidQuery, coreinventory.MaxReferenceFilters,
		)
	}

	if len(rawRefs) > 0 {
		f.references = make(map[string]coreinventory.UnitName, len(rawRefs))
	}

	for i, raw := range rawRefs {
		obj, err := parseReferenceFilter(raw, ns)
		if err != nil {
			return unitFilter{}, fmt.Errorf("%w: reference query value %d: %w", errInvalidQuery, i+1, err)
		}

		f.references[obj.String()] = unitNameOf(obj)
	}

	states, stateErr := parseStateFilter(query.All("state"))
	if stateErr != nil {
		return unitFilter{}, stateErr
	}

	f.states = states

	return f, nil
}

// parseStateFilter reads the state query values of a unit list. The match is
// exact. More than maxStateFilters raw values, or a value that is not a unit
// state, gives an error that names the valid values. It returns nil when raw
// is empty, and else the set of states without duplicates.
func parseStateFilter(raw []string) (map[coreinventory.State]struct{}, error) {
	if len(raw) > maxStateFilters {
		return nil, fmt.Errorf(
			"%w: send at most %d state query values; the valid values are %s",
			errInvalidQuery, maxStateFilters, coreinventory.ValidStateList(),
		)
	}

	if len(raw) == 0 {
		return nil, nil //nolint:nilnil // No state value means no state filter; the nil map says so.
	}

	set := make(map[coreinventory.State]struct{}, len(raw))

	for i, value := range raw {
		s, err := coreinventory.ParseState(value)
		if err != nil {
			return nil, fmt.Errorf("%w: state query value %d: %w", errInvalidQuery, i+1, err)
		}

		set[s] = struct{}{}
	}

	return set, nil
}

// parseLabelFilter splits raw at the first equals sign and checks both parts.
func parseLabelFilter(raw string) (labelFilter, error) {
	key, value, ok := strings.Cut(raw, "=")
	if !ok {
		return labelFilter{}, errLabelFormat
	}

	if !coreinventory.ValidLabelKey(key) {
		return labelFilter{}, errLabelKey
	}

	if !coreinventory.ValidLabelValue(value) {
		return labelFilter{}, errLabelValue
	}

	return labelFilter{key: key, value: value}, nil
}

// parseReferenceFilter reads a unit reference and checks that it names ns.
func parseReferenceFilter(raw string, ns namespace.Name) (identity.Object, error) {
	obj, err := identity.ParseObject(raw)
	if err != nil || !obj.IsUnit() {
		return identity.Object{}, errReferenceFormat
	}

	if obj.Namespace() != ns {
		return identity.Object{}, errReferenceNamespace
	}

	return obj, nil
}
