package profile

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// useUnitOutputs is the "use" of a provider block that reads the outputs of
// stacks and workspaces.
const useUnitOutputs = "outputs/opendustpan"

// Limits of one block that reads the outputs of units.
const (
	maxBlockUnits      = 20
	maxUnitOutputs     = 100
	maxOutputNameBytes = 256
)

// Keys of a block that reads the outputs of units.
const (
	blockUse     = "use"
	blockWith    = "with"
	blockTimeout = "timeout"
	blockNever   = "neverStore"
	withUnits    = "units"
	unitRef      = "unit"
	unitOutputs  = "outputs"
)

var unitKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// unitSources checks the inputs of each block of d that reads the outputs of
// units, for a save of a profile of ns, and returns the source that each key
// names, in the order of the text and with no stable ID. It resolves no unit
// and checks no grant. It returns ErrInvalid, with the path of the input.
// ParseDocument does not know the namespace, so it does not call this.
func (d *Document) unitSources(ns namespace.Name) ([]UnitRead, error) {
	if err := d.checkUse(); err != nil {
		return nil, err
	}

	var out []UnitRead

	for _, b := range d.unitBlocks() {
		units, err := checkUnitBlock(ns, topProviders+"."+blockName(b.name), b.node)
		if err != nil {
			return nil, err
		}

		for i := range units {
			units[i].Block = b.name
		}

		out = append(out, units...)
	}

	return out, nil
}

// checkUse refuses a block whose use holds an expression. The save finds the
// blocks that read outputs from the text of use, so an expression would hide one.
func (d *Document) checkUse() error {
	blocks := mapGet(d.root, topProviders)
	if blocks == nil {
		return nil
	}

	for i := 0; i < len(blocks.Content); i += pairSize {
		if use := useOf(blocks.Content[i+1]); use != nil && holdsTemplate(use.Value) {
			return fmt.Errorf("%w: %s.%s.%s must be plain text: an expression is not allowed here",
				ErrInvalid, topProviders, blockName(blocks.Content[i].Value), blockUse)
		}
	}

	return nil
}

// unitBlock is a provider block that reads the outputs of units.
type unitBlock struct {
	name string
	node *yaml.Node
}

func (d *Document) unitBlocks() []unitBlock {
	blocks := mapGet(d.root, topProviders)
	if blocks == nil {
		return nil
	}

	var out []unitBlock

	for i := 0; i < len(blocks.Content); i += pairSize {
		use := useOf(blocks.Content[i+1])
		if use != nil && use.Value == useUnitOutputs {
			out = append(out, unitBlock{name: blocks.Content[i].Value, node: blocks.Content[i+1]})
		}
	}

	return out
}

// blockName returns the name of a block for an error text. A name that is long
// or that holds a character to escape is cut and quoted.
func blockName(name string) string {
	if echo := ident.Echo(name); echo != `"`+name+`"` {
		return echo
	}

	return name
}

// checkUnitBlock checks a block and returns its sources, with no block name.
func checkUnitBlock(ns namespace.Name, path string, block *yaml.Node) ([]UnitRead, error) {
	// The allowlist below refuses this key too. It is a known key of a block, so the
	// answer says that the block does not have it yet.
	if mapGet(block, blockNever) != nil {
		return nil, fmt.Errorf(
			"%w: %s.%s is not supported on this block yet: remove the key",
			ErrInvalid,
			path,
			blockNever,
		)
	}

	// An allowlist, so a flag on the block fails the save: a run of an untrusted ref
	// never gets an output. The server writes the ID into each block at a save, so a
	// text that a person read and sends back has it.
	keys, err := onlyKeys(path, block, blockUse, blockWith, blockTimeout, blockID)
	if err != nil {
		return nil, err
	}

	with, err := onlyKeys(path+"."+blockWith, keys[blockWith], withUnits)
	if err != nil {
		return nil, err
	}

	units, path := with[withUnits], path+"."+blockWith+"."+withUnits
	if units == nil || units.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: %s must be a map of stacks and workspaces", ErrInvalid, path)
	}

	if n := len(units.Content) / pairSize; n < 1 || n > maxBlockUnits {
		return nil, fmt.Errorf("%w: %s has %d stacks and workspaces: give 1 to %d", ErrInvalid, path, n, maxBlockUnits)
	}

	out := make([]UnitRead, 0, len(units.Content)/pairSize)

	for i := 0; i < len(units.Content); i += pairSize {
		key := units.Content[i].Value
		if !unitKeyRe.MatchString(key) {
			return nil, fmt.Errorf(
				"%w: %s: the key %s must have 1 to 64 letters, digits or _, and no digit at the start",
				ErrInvalid,
				path,
				ident.Echo(key),
			)
		}

		unit, err := checkUnitRead(ns, path+"."+key, units.Content[i+1])
		if err != nil {
			return nil, err
		}

		out = append(out, UnitRead{Block: "", Key: key, Unit: unit})
	}

	return out, nil
}

// checkUnitRead checks the unit and the output names of one key of units, and
// returns the unit.
func checkUnitRead(ns namespace.Name, path string, n *yaml.Node) (identity.Object, error) {
	keys, err := onlyKeys(path, n, unitRef, unitOutputs)
	if err != nil {
		return identity.Object{}, err
	}

	unit, err := checkUnitRef(ns, path+"."+unitRef, keys[unitRef])
	if err != nil {
		return identity.Object{}, err
	}

	path += "." + unitOutputs

	names := keys[unitOutputs]
	if names == nil || names.Kind != yaml.SequenceNode {
		return identity.Object{}, fmt.Errorf("%w: %s must be a list of output names", ErrInvalid, path)
	}

	if c := len(names.Content); c < 1 || c > maxUnitOutputs {
		return identity.Object{}, fmt.Errorf("%w: %s has %d names: give 1 to %d", ErrInvalid, path, c, maxUnitOutputs)
	}

	seen := make(map[string]bool, len(names.Content))

	for i, n := range names.Content {
		name, err := outputName(fmt.Sprintf("%s[%d]", path, i), n)
		if err != nil {
			return identity.Object{}, err
		}

		if seen[name] {
			return identity.Object{}, fmt.Errorf("%w: %s has the name %q two times", ErrInvalid, path, name)
		}

		seen[name] = true
	}

	return unit, nil
}

// checkUnitRef returns the unit reference in ns that n is the plain text of.
func checkUnitRef(ns namespace.Name, path string, n *yaml.Node) (identity.Object, error) {
	text, err := plainText(path, n)
	if err != nil {
		return identity.Object{}, err
	}

	obj, err := identity.ParseObject(text)
	if err != nil || !obj.IsUnit() {
		return identity.Object{}, fmt.Errorf(
			"%w: %s: %s is not a stack or a workspace: write <tool>:<namespace>/<name>",
			ErrInvalid,
			path,
			ident.Echo(text),
		)
	}

	if obj.Namespace() != ns {
		return identity.Object{}, fmt.Errorf(
			"%w: %s: %s is not in the namespace %s of the profile",
			ErrInvalid,
			path,
			ident.Echo(text),
			ns,
		)
	}

	return obj, nil
}

// outputName returns the name of an output that n holds.
func outputName(path string, n *yaml.Node) (string, error) {
	name, err := plainText(path, n)
	if err != nil {
		return "", err
	}

	if name == "" || len(name) > maxOutputNameBytes {
		return "", fmt.Errorf("%w: %s has %d bytes: an output name has 1 to %d",
			ErrInvalid, path, len(name), maxOutputNameBytes)
	}

	// ParseDocument refuses text that is not UTF-8, but a YAML escape can make a hidden character.
	if ident.HasHidden(name) {
		return "", fmt.Errorf("%w: %s: the output name %q has a control character or a hidden character",
			ErrInvalid, path, name)
	}

	return name, nil
}

// plainText returns the text of n. It refuses a value that is not text and a
// text with an expression. The save must know the text: it finds the units from it.
func plainText(path string, n *yaml.Node) (string, error) {
	if n == nil || n.Kind != yaml.ScalarNode || n.ShortTag() != tagStr {
		return "", fmt.Errorf("%w: %s must be text", ErrInvalid, path)
	}

	if holdsTemplate(n.Value) {
		return "", fmt.Errorf("%w: %s must be plain text: an expression is not allowed here", ErrInvalid, path)
	}

	return n.Value, nil
}

// onlyKeys returns the values of the map n by their keys. It refuses a value
// that is not a map and a key that is not in allowed.
func onlyKeys(path string, n *yaml.Node, allowed ...string) (map[string]*yaml.Node, error) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: %s must be a map", ErrInvalid, path)
	}

	values := make(map[string]*yaml.Node, len(allowed))

	for i := 0; i < len(n.Content); i += pairSize {
		key := n.Content[i].Value
		if !slices.Contains(allowed, key) {
			return nil, fmt.Errorf("%w: %s: the key %s is not allowed in a block of %s: use only %s",
				ErrInvalid, path, ident.Echo(key), useUnitOutputs, strings.Join(allowed, ", "))
		}

		values[key] = n.Content[i+1]
	}

	return values, nil
}
