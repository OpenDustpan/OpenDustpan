package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// Phases of a local step state.
const (
	// StepStarting is the state before the process of the step starts.
	StepStarting = "starting"
	// StepRunning is the state while the process of the step runs.
	StepRunning = "running"
	// StepDone is the state after the process ended and its exit code is
	// stored.
	StepDone = "done"
)

// maxStepStateBytes is the largest step state file that the launcher reads.
const maxStepStateBytes = 64 << 10

// Errors of the step state store. Each one fails closed: the launcher starts
// no step on one of them.
var (
	// ErrStepStateName reports a step name that is not valid.
	ErrStepStateName = errors.New("the step name is not valid")
	// ErrStepStateInvalid reports a state or a state file that is not valid.
	ErrStepStateInvalid = errors.New("the step state is not valid")
)

// StepState is the durable local state of one step. After a restart the
// launcher reads it, starts no step twice, and reports the stored exit once.
type StepState struct {
	Name       string    `json:"name"`
	State      string    `json:"state"`
	ExitCode   int       `json:"exitCode"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	LogChunks  int       `json:"logChunks"`
	LogSHA256  string    `json:"logSha256"`
	// NextLogSeq is the sequence number of the next log chunk.
	NextLogSeq int `json:"nextLogSeq"`
	// Reported is true after the server stored the exit of the step.
	Reported bool `json:"reported"`
}

// StepStore keeps one state file for each step in one directory. Only this
// type reads or writes the state files.
type StepStore struct {
	dir string
}

// NewStepState returns the store of the directory dir. It creates no file.
func NewStepState(dir string) *StepStore {
	return &StepStore{dir: dir}
}

// stepFileName returns the name of the state file of a step.
func stepFileName(name string) string {
	return name + ".json"
}

// Load returns the state of the step name. It wraps os.ErrNotExist when the
// step has no state file, and fails closed on a name or a file that is not
// valid.
func (s *StepStore) Load(name string) (StepState, error) {
	// Defense in depth: the caller checks the step name; this check stays so
	// that a hostile name never reaches a path.
	if !job.ValidStepName(name) {
		return StepState{}, ErrStepStateName
	}

	root, err := s.open()
	if err != nil {
		return StepState{}, err
	}

	data, readErr := readLimited(root, stepFileName(name))

	if err := root.Close(); err != nil && readErr == nil {
		return StepState{}, fmt.Errorf("close the step state directory: %w", err)
	}

	if readErr != nil {
		return StepState{}, readErr
	}

	var st StepState
	if err := json.Unmarshal(data, &st); err != nil {
		return StepState{}, fmt.Errorf("%w: decode: %w", ErrStepStateInvalid, err)
	}

	// Defense in depth: a state file is untrusted input; the name and the
	// state in the file must be valid, and the name must be the step that
	// asked for it.
	if st.Name != name {
		return StepState{}, fmt.Errorf("%w: the file belongs to another step", ErrStepStateInvalid)
	}

	return st, nil
}

// readLimited reads the file name in root, up to maxStepStateBytes.
func readLimited(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open the step state: %w", err)
	}

	data, err := io.ReadAll(io.LimitReader(f, maxStepStateBytes+1))
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = closeErr
	}

	if err != nil {
		return nil, fmt.Errorf("read the step state: %w", err)
	}

	if len(data) > maxStepStateBytes {
		return nil, fmt.Errorf("%w: the file is too large", ErrStepStateInvalid)
	}

	return data, nil
}

// Save writes the state of a step. The write is atomic: a restart reads the
// old state or the new state, never a part of one.
func (s *StepStore) Save(st StepState) error {
	if !job.ValidStepName(st.Name) {
		return ErrStepStateName
	}

	switch st.State {
	case StepStarting, StepRunning, StepDone:
	default:
		return fmt.Errorf("%w: the state is not known", ErrStepStateInvalid)
	}

	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode the step state: %w", err)
	}

	root, err := s.open()
	if err != nil {
		return err
	}

	writeErr := writeAtomic(root, stepFileName(st.Name), data)

	if err := root.Close(); err != nil && writeErr == nil {
		return fmt.Errorf("close the step state directory: %w", err)
	}

	return writeErr
}

// open opens the directory of the store as a root, and creates it first.
func (s *StepStore) open() (*os.Root, error) {
	if err := os.MkdirAll(s.dir, launcher.ModeDir); err != nil {
		return nil, fmt.Errorf("create the step state directory: %w", err)
	}

	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, fmt.Errorf("open the step state directory: %w", err)
	}

	return root, nil
}

// writeAtomic writes data to the file name in root through a temporary file
// and a rename.
func writeAtomic(root *os.Root, name string, data []byte) error {
	tmp := name + ".tmp"

	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, launcher.ModeFile)
	if err != nil {
		return fmt.Errorf("create the step state: %w", err)
	}

	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}

	if closeErr := f.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("write the step state: %w", err)
	}

	if err := root.Rename(tmp, name); err != nil {
		return fmt.Errorf("store the step state: %w", err)
	}

	return nil
}
