package provider

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/profile"
)

// Registry holds the adapters of an installation: one provider for each kind
// and name, and one rotator for each name. The wiring makes it once at start.
type Registry struct {
	byUse    map[string]entry
	rotators map[string]rotatorEntry
	now      func() time.Time
}

// Adapters are the adapters that NewRegistry holds.
type Adapters struct {
	Providers []Provider
	Rotators  []Rotator
}

// NewRegistry returns a registry of a. It returns profile.ErrConflict for two
// providers with one kind and one name, or two rotators with one name, and
// profile.ErrInvalid for a nil adapter, an adapter name that is not valid, an
// unknown kind, or a spec that fails CheckSpec or CheckRotatorSpec. now is the
// clock of Run; nil means time.Now.
func NewRegistry(now func() time.Time, a Adapters) (*Registry, error) {
	if now == nil {
		now = time.Now
	}

	ps := a.Providers
	r := &Registry{
		byUse:    make(map[string]entry, len(ps)),
		rotators: make(map[string]rotatorEntry, len(a.Rotators)),
		now:      now,
	}

	if err := r.addRotators(a.Rotators); err != nil {
		return nil, err
	}

	for i, p := range ps {
		if p == nil {
			return nil, fmt.Errorf("%w: provider %d is nil", profile.ErrInvalid, i)
		}

		name, kind := p.Adapter(), p.Kind()
		if err := checkName(name); err != nil {
			return nil, fmt.Errorf("provider %d: %w", i, err)
		}

		if !kind.Valid() {
			return nil, fmt.Errorf("%w: provider %s has an unknown kind", profile.ErrInvalid, name)
		}

		spec := cloneSpec(p.Spec())
		if err := CheckSpec(kind, &spec); err != nil {
			return nil, fmt.Errorf("provider %s/%s: %w", kind, name, err)
		}

		use := string(kind) + "/" + name
		if _, dup := r.byUse[use]; dup {
			return nil, fmt.Errorf("%w: two providers are %s", profile.ErrConflict, use)
		}

		r.byUse[use] = entry{p: p, spec: spec}
	}

	return r, nil
}

// cloneSpec keeps the fields checked at registration private to the registry.
// Neither an adapter nor a reader may change the secret marks used by Run.
// Field holds only strings and booleans.
func cloneSpec(s Spec) Spec {
	s.Inputs = slices.Clone(s.Inputs)
	s.Outputs = slices.Clone(s.Outputs)

	return s
}

// entry is one adapter of the registry, with the spec that NewRegistry
// checked.
type entry struct {
	p    Provider
	spec Spec
}

// Spec returns the kind and a copy of the spec of the adapter of use, which is
// "<kind>/<name>", for example "login/oidc". The save check and the console
// read it. It returns ErrUnknownProvider, which wraps profile.ErrInvalid, for
// a use that names no adapter.
func (r *Registry) Spec(use string) (Kind, Spec, error) {
	e, err := r.lookup(use)
	if err != nil {
		return "", Spec{Inputs: nil, Outputs: nil, MintsTokens: false}, err
	}

	return e.p.Kind(), cloneSpec(e.spec), nil
}

// Uses returns the use of each adapter, sorted.
func (r *Registry) Uses() []string {
	out := make([]string, 0, len(r.byUse))
	for use := range r.byUse {
		out = append(out, use)
	}

	slices.Sort(out)

	return out
}

// RotatorSpec returns a copy of the spec of the rotator name, for the save
// check and the console. It returns ErrUnknownProvider, which wraps
// profile.ErrInvalid, for a name that names no rotator.
func (r *Registry) RotatorSpec(name string) (RotatorSpec, error) {
	e, err := r.rotator(name)
	if err != nil {
		return RotatorSpec{}, err
	}

	return cloneRotatorSpec(e.spec), nil
}

// Rotators returns the name of each rotator, sorted.
func (r *Registry) Rotators() []string {
	out := make([]string, 0, len(r.rotators))
	for name := range r.rotators {
		out = append(out, name)
	}

	slices.Sort(out)

	return out
}

func (r *Registry) lookup(use string) (entry, error) {
	kind, name, ok := strings.Cut(use, "/")
	if !ok || !Kind(kind).Valid() || checkName(name) != nil {
		return entry{}, fmt.Errorf("%w: %w: use is <kind>/<name>, with the kind login, secrets or outputs",
			profile.ErrInvalid, ErrUnknownProvider)
	}

	e, found := r.byUse[use]
	if !found {
		return entry{}, fmt.Errorf("%w: %w: %s", profile.ErrInvalid, ErrUnknownProvider, use)
	}

	return e, nil
}

// rotatorEntry is one rotator of the registry, with the spec that NewRegistry
// checked.
type rotatorEntry struct {
	r    Rotator
	spec RotatorSpec
}

// addRotators adds rs to the registry. It refuses a nil rotator, a name that is
// not valid, a spec that fails CheckRotatorSpec and a second rotator with one
// name.
func (r *Registry) addRotators(rs []Rotator) error {
	for i, rot := range rs {
		if rot == nil {
			return fmt.Errorf("%w: rotator %d is nil", profile.ErrInvalid, i)
		}

		name := rot.Adapter()
		if err := checkName(name); err != nil {
			return fmt.Errorf("rotator %d: %w", i, err)
		}

		spec := cloneRotatorSpec(rot.Spec())
		if err := CheckRotatorSpec(&spec); err != nil {
			return fmt.Errorf("rotator %s: %w", name, err)
		}

		if _, dup := r.rotators[name]; dup {
			return fmt.Errorf("%w: two rotators are %s", profile.ErrConflict, name)
		}

		r.rotators[name] = rotatorEntry{r: rot, spec: spec}
	}

	return nil
}

// cloneRotatorSpec keeps the spec checked at registration private to the
// registry. Field holds only strings, booleans and an int.
func cloneRotatorSpec(s RotatorSpec) RotatorSpec {
	s.Inputs = slices.Clone(s.Inputs)
	s.Targets = slices.Clone(s.Targets)
	s.Outputs = slices.Clone(s.Outputs)
	s.ServerMade = slices.Clone(s.ServerMade)

	return s
}
