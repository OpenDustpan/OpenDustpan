// Package execution holds the execution block: the image, the commands of each
// operation kind and the timeouts that a file in a repository or a profile gives to the
// jobs of a unit.
//
// A block is text that a person who does not administer the server can write. Parse and
// ParseNode are the only ways to make a Block with a value, and they refuse the whole
// text for one part that is not valid. A block has no field for a pool, an identity, a
// network, a credential or a profile, so a block cannot carry one.
package execution

import (
	"errors"
	"maps"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
)

// The errors of this package.
var (
	// ErrInvalid reports a text that is not a valid execution block.
	ErrInvalid = errors.New("execution block is not valid")
	// ErrLimit reports a text above MaxBytes.
	ErrLimit = errors.New("execution block is above the limit")
)

// The limits of a block.
const (
	// MaxBytes is the largest text of a file and of a block.
	MaxBytes = 64 << 10
	// MinPhaseTimeout and MaxPhaseTimeout bound the timeout of a phase.
	MinPhaseTimeout = time.Minute
	MaxPhaseTimeout = 24 * time.Hour
	// minStepTimeout is the smallest timeout of a step. The runner protocol counts in
	// milliseconds and reads zero as the default, so a smaller value could become an hour.
	minStepTimeout = time.Second
	// maxImageName is the largest length of the registry host and the path of an image.
	maxImageName = 255
	// maxDetail is the largest number of characters of another error in an error text.
	maxDetail = 300
)

// Block is a checked execution block. The zero value names nothing, so each value is the
// default of the tool.
type Block struct {
	image    string
	commands map[job.Operation][]job.Step
	timeouts map[job.PhaseKind]time.Duration
}

// Image returns the image reference with its digest, or "" when the block names none.
func (b *Block) Image() string { return b.image }

// Commands returns a copy of the steps for op, and whether the block names them. The
// server marked each step with job.MarkCustomSteps.
func (b *Block) Commands(op job.Operation) ([]job.Step, bool) {
	steps, ok := b.commands[op]
	if !ok {
		return nil, false
	}

	out := slices.Clone(steps)
	for i := range out {
		out[i].Args = slices.Clone(out[i].Args)
		out[i].Env = maps.Clone(out[i].Env)
		out[i].Outputs = slices.Clone(out[i].Outputs)
	}

	return out, true
}

// Timeout returns the timeout of the steps of phase, and whether the block names it.
func (b *Block) Timeout(phase job.PhaseKind) (time.Duration, bool) {
	d, ok := b.timeouts[phase]

	return d, ok
}
