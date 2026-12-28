package outputshare

import (
	"iter"
	"maps"
	"slices"
)

// Decision is the answer of an allowed read. Unfiltered and SharedBy make it.
// The zero value shares nothing.
type Decision struct {
	// Kind is the way of the read.
	Kind ReadKind
	// Rules holds the ID of each rule that gave an output of the answer,
	// sorted. It is empty for a read by a principal, for a read by a job of its
	// own unit and for a check before the load of the outputs.
	Rules []ID
	// Secrets is true when the answer may hold the value of a secret output.
	Secrets bool

	// shared holds the rules that gave each output, by the name of the output.
	shared map[string][]ID
	// unfiltered is true for a read that no rule limits.
	unfiltered bool
}

// Unfiltered returns the decision of a read that no rule limits: a read by a
// principal, or a read by a job of its own unit.
func Unfiltered(kind ReadKind, secrets bool) Decision {
	return Decision{Kind: kind, Rules: nil, Secrets: secrets, shared: nil, unfiltered: true}
}

// SharedBy returns the decision of a read that rules limit. It shares each
// output of loaded that one of the rules shares, and never the value of a
// secret one. A name that is in loaded two times is shared only when the rules
// share both outputs.
func SharedBy(kind ReadKind, rules []Rule, loaded []OutputName) Decision {
	shared := make(map[string][]ID, len(loaded))
	refused := make(map[string]bool)

	for _, o := range loaded {
		ids := sharers(rules, o)
		refused[o.Name] = refused[o.Name] || len(ids) == 0
		shared[o.Name] = union(shared[o.Name], ids)
	}

	var gave []ID

	for name, ids := range shared {
		if refused[name] {
			delete(shared, name)

			continue
		}

		gave = union(gave, ids)
	}

	return Decision{Kind: kind, Rules: gave, Secrets: false, shared: shared, unfiltered: false}
}

// sharers returns the ID of each rule that shares o.
func sharers(rules []Rule, o OutputName) []ID {
	var ids []ID

	for i := range rules {
		if rules[i].Shares.Shares(o) {
			ids = append(ids, rules[i].ID)
		}
	}

	return ids
}

// union returns the IDs of a and b, sorted, each one time.
func union(a, b []ID) []ID {
	ids := slices.Concat(a, b)
	slices.Sort(ids)

	return slices.Compact(ids)
}

// Shares reports whether the answer may hold the output with this name. For a
// read that rules limit, it is false for a name that the caller did not load.
func (d Decision) Shares(name string) bool {
	return d.unfiltered || len(d.shared[name]) > 0
}

// Limited reports whether rules limit the read. It is true for the zero value.
func (d Decision) Limited() bool { return !d.unfiltered }

// Shared gives the name of each output that the rules share with a job, ordered,
// with the rules that share it. It is empty for a read that no rule limits.
func (d Decision) Shared() iter.Seq2[string, []ID] {
	return func(yield func(string, []ID) bool) {
		for _, name := range slices.Sorted(maps.Keys(d.shared)) {
			if !yield(name, slices.Clone(d.shared[name])) {
				return
			}
		}
	}
}
