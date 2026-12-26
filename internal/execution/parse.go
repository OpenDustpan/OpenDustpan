package execution

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/job"
)

// blockKey is the one key of a file.
const blockKey = "execution"

// imagePattern is an image reference with a registry host, a path, an optional tag and a
// digest. The groups are the host, the port, the path and the tag. A tag alone does not
// match, because a tag can move after the check. The pattern is narrower than the grammar
// of a container runtime: the launcher accepts small letters only.
var imagePattern = regexp.MustCompile(
	`^([a-z0-9]+(?:-+[a-z0-9]+)*(?:\.[a-z0-9]+(?:-+[a-z0-9]+)*)*)(?::([0-9]{1,5}))?` +
		`((?:/[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*)+)(?::([a-z0-9_][a-z0-9._-]{0,127}))?@sha256:[0-9a-f]{64}$`,
)

// Parse decodes the text of a settings file: one YAML map with the one key execution. It
// returns ErrLimit for a text above MaxBytes, before the decode, and ErrInvalid for a
// text that is not a valid block.
func Parse(text []byte) (Block, error) {
	root, err := decode(text)
	if err != nil {
		return Block{}, err
	}

	var block *yaml.Node

	err = eachField(root, "the file", func(key string, value *yaml.Node) error {
		if key != blockKey {
			return errUnknownField
		}

		block = value

		return nil
	})
	if err != nil {
		return Block{}, err
	}

	if block == nil {
		return Block{}, fmt.Errorf("%w: the file has no key %q", ErrInvalid, blockKey)
	}

	return blockOf(block)
}

// ParseBlock decodes the text of a block with no key execution, as Encode writes it. It
// returns the errors of Parse.
func ParseBlock(text []byte) (Block, error) {
	root, err := decode(text)
	if err != nil {
		return Block{}, err
	}

	return blockOf(root)
}

// ParseNode decodes the value of the key execution of a larger document, such as a
// profile. The limit counts the block as the YAML encoder writes it, so the other parts
// of the document and the spacing of the block do not count. It returns the errors of
// Parse, with the lines of the document.
func ParseNode(n *yaml.Node) (Block, error) {
	if n == nil {
		return Block{}, fmt.Errorf("%w: it is empty", ErrInvalid)
	}

	if err := checkNode(n); err != nil {
		return Block{}, err
	}

	text, err := Encode(n)
	if err != nil {
		return Block{}, fmt.Errorf("%w: write it: %s", ErrInvalid, ident.Brief(err))
	}

	if len(text) > MaxBytes {
		return Block{}, tooLarge(len(text))
	}

	// A start reads the block as the encoder writes it. The encoder can change a
	// folded text, and then a job would run another command than the one that a
	// person wrote and read.
	var stored yaml.Node

	const changed = "the text changes when the server writes it for a job: write it with | or in quotes"

	if err := yaml.Unmarshal(text, &stored); err != nil || len(stored.Content) != 1 {
		return Block{}, invalidAt(n, changed)
	}

	if other := changedNode(n, stored.Content[0]); other != nil {
		return Block{}, invalidAt(other, changed)
	}

	return blockOf(n)
}

// encodeIndent is the indentation of an encoded block. The encoder changes other texts with
// another indentation, so ParseNode checks the text of this one.
const encodeIndent = 2

// Encode writes the block n as YAML. The caller of ParseNode uses it to give the block of a
// document to a start, so the text that ParseNode checks is the text that the start reads.
func Encode(n *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer

	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(encodeIndent)

	if err := errors.Join(enc.Encode(n), enc.Close()); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

func tooLarge(size int) error {
	return fmt.Errorf("%w: it has %d bytes, the limit is %d", ErrLimit, size, MaxBytes)
}

// decode reads the one YAML document of text and checks each node of it.
func decode(text []byte) (*yaml.Node, error) {
	if len(text) > MaxBytes {
		return nil, tooLarge(len(text))
	}

	if !utf8.Valid(text) {
		return nil, fmt.Errorf("%w: it is not valid UTF-8", ErrInvalid)
	}

	dec := yaml.NewDecoder(bytes.NewReader(text))

	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: it is empty", ErrInvalid)
		}

		return nil, fmt.Errorf("%w: it is not valid YAML: %s", ErrInvalid, ident.Brief(err))
	}

	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: it holds more than one YAML document", ErrInvalid)
	}

	// Defense in depth: the decoder makes one document with one node for each text that it
	// accepts. This check stays so that another version of the library cannot make the
	// index below panic. eachField is the check that refuses a text with no map.
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, fmt.Errorf("%w: it must be a map", ErrInvalid)
	}

	if err := checkNode(doc.Content[0]); err != nil {
		return nil, err
	}

	return doc.Content[0], nil
}

// scalarTags are the types of a value that a block can hold. A null is not one of them:
// a key with no value could look like a setting that has an effect.
//
//nolint:gochecknoglobals // A fixed list, read only.
var scalarTags = []string{"!!str", "!!int", "!!float", "!!bool", "!!timestamp"}

// checkNode refuses, at any depth, an anchor, an alias, a merge key, a tag of another
// type, a null and an expression.
func checkNode(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return invalidAt(n, "anchors and aliases are not allowed")
	}

	if err := checkTag(n); err != nil {
		return err
	}

	// A reviewer reads these values before a preview runs. A hidden character can make
	// them look like another command.
	if strings.ContainsFunc(n.Value, func(r rune) bool { return ident.IsHiddenRuneExcept(r, '\n', '\t') }) {
		return invalidAt(n, "hidden characters are not allowed")
	}

	if strings.Contains(n.Value, "${") {
		return invalidAt(n, "expressions are not allowed: a block gives no secret to a command")
	}

	for _, c := range n.Content {
		if err := checkNode(c); err != nil {
			return err
		}
	}

	return nil
}

// checkTag refuses a node whose type a block cannot hold.
func checkTag(n *yaml.Node) error {
	tag := n.ShortTag()

	switch {
	case n.Style&yaml.TaggedStyle != 0:
		return invalidAt(n, "tags are not allowed")
	case n.Kind == yaml.ScalarNode && tag == "!!merge":
		return invalidAt(n, "merge keys are not allowed")
	case n.Kind == yaml.ScalarNode && !slices.Contains(scalarTags, tag):
		return invalidAt(n, "a value must be a text, a number or a boolean: leave out a key that has no value")
	default:
		return nil
	}
}

// errUnknownField is what the function of eachField returns for a key that it does not
// know. eachField then names the key and the line.
var errUnknownField = errors.New("unknown field")

// eachField calls set for each key of the map n. It refuses a node that is not a map, a
// key that is not a text, a duplicate key and an unknown key.
func eachField(n *yaml.Node, what string, set func(key string, value *yaml.Node) error) error {
	if n.Kind != yaml.MappingNode {
		return invalidAt(n, what+" must be a map")
	}

	seen := make(map[string]bool, len(n.Content)/2) //nolint:mnd // A map node holds a key and a value for each entry.

	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			return invalidAt(key, "a key must be a text")
		}

		if seen[key.Value] {
			return invalidAt(key, "the key "+ident.Echo(key.Value)+" is there twice")
		}

		seen[key.Value] = true

		err := set(key.Value, value)
		if errors.Is(err, errUnknownField) {
			return invalidAt(key, what+" has no field "+ident.Echo(key.Value))
		}

		if err != nil {
			return err
		}
	}

	return nil
}

func blockOf(n *yaml.Node) (Block, error) {
	var b Block

	err := eachField(n, "the block", func(key string, value *yaml.Node) error {
		var err error

		switch key {
		case "image":
			b.image, err = imageOf(value)
		case "commands":
			b.commands, err = commandsOf(value)
		case "timeouts":
			b.timeouts, err = timeoutsOf(value)
		default:
			err = errUnknownField
		}

		return err
	})
	if err != nil {
		return Block{}, err
	}

	return b, nil
}

func imageOf(n *yaml.Node) (string, error) {
	image, err := textOf(n, "image")
	if err != nil {
		return "", err
	}

	if !validImage(image) {
		return "", invalidAt(n, "image must be a registry host, a path and a digest in small letters, for example "+
			"registry.example/tofu@sha256: and 64 hexadecimal digits")
	}

	return image, nil
}

// validImage reports whether image names its registry and its digest. A reference with no
// registry host is refused, because a container runtime puts a default registry in front
// of it. The text would then show another registry than the one that gives the image.
func validImage(image string) bool {
	parts := imagePattern.FindStringSubmatch(image)
	if parts == nil {
		return false
	}

	host, port, path := parts[1], parts[2], parts[3]

	if port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}

	named := strings.Contains(host, ".") || port != "" || host == "localhost"

	return named && len(host)+len(path) <= maxImageName
}

func commandsOf(n *yaml.Node) (map[job.Operation][]job.Step, error) {
	out := map[job.Operation][]job.Step{}

	err := eachField(n, "commands", func(key string, value *yaml.Node) error {
		op := job.Operation(key)
		if !op.Valid() {
			return errUnknownField
		}

		steps, err := stepsOf(value)
		if err != nil {
			return err
		}

		if err := checkSteps(op, steps); err != nil {
			return invalidAt(value, "the commands of "+string(op)+": "+ident.Brief(err))
		}

		out[op] = job.MarkCustomSteps(steps)

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

// errPhase reports steps that do not fit the phases of their operation.
var errPhase = errors.New("wrong phase")

// checkSteps checks the steps of op with the rules of a job, and that they are for the
// phases that a job of op has.
func checkSteps(op job.Operation, steps []job.Step) error {
	if err := job.ValidateSteps(steps); err != nil {
		return err
	}

	phases, err := job.DefaultPhases(job.ExecutorRunner, op)
	if err != nil {
		return fmt.Errorf("find the phases: %w", err)
	}

	for i := range steps {
		if !slices.Contains(phases, steps[i].Phase) {
			return fmt.Errorf("%w: step %q is for the phase %s, which this operation does not have", errPhase,
				steps[i].Name, steps[i].Phase)
		}
	}

	for _, p := range phases {
		if !slices.ContainsFunc(steps, func(s job.Step) bool { return s.Phase == p }) {
			return fmt.Errorf("%w: there is no step for the phase %s", errPhase, p)
		}
	}

	return nil
}

func stepsOf(n *yaml.Node) ([]job.Step, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, invalidAt(n, "the commands of an operation must be a list")
	}

	out := make([]job.Step, 0, len(n.Content))

	for _, c := range n.Content {
		s, err := stepOf(c)
		if err != nil {
			return nil, err
		}

		out = append(out, s)
	}

	return out, nil
}

func stepOf(n *yaml.Node) (job.Step, error) {
	var s job.Step

	err := eachField(n, "a command", func(key string, value *yaml.Node) error {
		var (
			text string
			err  error
		)

		switch key {
		case "name":
			s.Name, err = textOf(value, key)
		case "role":
			text, err = textOf(value, key)
			s.Role = job.StepRole(text)
		case "phase":
			text, err = textOf(value, key)
			s.Phase = job.PhaseKind(text)
		case "args":
			s.Args, err = textsOf(value, key)
		case "env":
			s.Env, err = envOf(value)
		case "dir":
			s.Dir, err = textOf(value, key)
		case "timeout":
			s.Timeout, err = durationOf(value, minStepTimeout, job.MaxStepTimeout)
		case "allowFailure":
			s.AllowFailure, err = boolOf(value, key)
		case "outputs":
			s.Outputs, err = outputsOf(value)
		default:
			err = errUnknownField
		}

		return err
	})
	if err != nil {
		return job.Step{}, err
	}

	return s, nil
}

func envOf(n *yaml.Node) (map[string]string, error) {
	out := map[string]string{}

	err := eachField(n, "env", func(key string, value *yaml.Node) error {
		text, err := textOf(value, "a variable")
		if err != nil {
			return err
		}

		out[key] = text

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func outputsOf(n *yaml.Node) ([]job.Output, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, invalidAt(n, "outputs must be a list")
	}

	out := make([]job.Output, 0, len(n.Content))

	for _, c := range n.Content {
		var o job.Output

		err := eachField(c, "an output", func(key string, value *yaml.Node) error {
			var (
				text string
				err  error
			)

			switch key {
			case "kind":
				text, err = textOf(value, key)
				o.Kind = job.OutputKind(text)
			case "path":
				o.Path, err = textOf(value, key)
			default:
				err = errUnknownField
			}

			return err
		})
		if err != nil {
			return nil, err
		}

		out = append(out, o)
	}

	return out, nil
}

func timeoutsOf(n *yaml.Node) (map[job.PhaseKind]time.Duration, error) {
	out := map[job.PhaseKind]time.Duration{}

	err := eachField(n, "timeouts", func(key string, value *yaml.Node) error {
		phase := job.PhaseKind(key)
		if phase != job.PhasePlan && phase != job.PhaseApply {
			return errUnknownField
		}

		d, err := durationOf(value, job.MinPhaseTimeout, job.MaxPhaseTimeout)
		if err != nil {
			return err
		}

		out[phase] = d

		return nil
	})
	if err != nil {
		return nil, err
	}

	return out, nil
}

func textOf(n *yaml.Node, what string) (string, error) {
	if n.Kind != yaml.ScalarNode {
		return "", invalidAt(n, what+" must be a text")
	}

	return n.Value, nil
}

func textsOf(n *yaml.Node, what string) ([]string, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, invalidAt(n, what+" must be a list")
	}

	out := make([]string, 0, len(n.Content))

	for _, c := range n.Content {
		text, err := textOf(c, "each value of "+what)
		if err != nil {
			return nil, err
		}

		out = append(out, text)
	}

	return out, nil
}

func boolOf(n *yaml.Node, what string) (bool, error) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!bool" {
		switch n.Value {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}

	return false, invalidAt(n, what+" must be true or false")
}

// durationOf reads a duration such as 30m, from least to most.
func durationOf(n *yaml.Node, least, most time.Duration) (time.Duration, error) {
	text, err := textOf(n, "a timeout")
	if err != nil {
		return 0, err
	}

	d, err := time.ParseDuration(text)
	if err != nil {
		return 0, invalidAt(n, "a timeout must be a duration, for example 30m")
	}

	if d < least || d > most {
		return 0, invalidAt(
			n,
			fmt.Sprintf("a timeout must be from %s to %s: leave it out for the default", least, most),
		)
	}

	return d, nil
}

func invalidAt(n *yaml.Node, text string) error {
	return fmt.Errorf("%w: line %d: %s", ErrInvalid, n.Line, text)
}

// changedNode returns the first node of a that has another value than the node at the same
// place of b, or nil. It ignores the style, the comments and the lines. The tag is an added
// layer: the encoder quotes a text that would read as a number, and this comparison does not
// rely on it.
func changedNode(a, b *yaml.Node) *yaml.Node {
	if a.Kind != b.Kind || a.ShortTag() != b.ShortTag() || a.Value != b.Value || len(a.Content) != len(b.Content) {
		return a
	}

	for i := range a.Content {
		if n := changedNode(a.Content[i], b.Content[i]); n != nil {
			return n
		}
	}

	return nil
}
