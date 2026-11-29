package run

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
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

// maxClaimPart is the longest job ID or phase name in a claim key.
const maxClaimPart = 128

// Errors of the step state store. Each one fails closed: the launcher starts
// no step on one of them.
var (
	// ErrStepStateName reports a step name that is not valid.
	ErrStepStateName = errors.New("the step name is not valid")
	// ErrStepStateClaim reports a claim key that is not valid.
	ErrStepStateClaim = errors.New("the claim of the step state is not valid")
	// ErrStepStateInvalid reports a state or a state file that is not valid.
	ErrStepStateInvalid = errors.New("the step state is not valid")
)

// ClaimKey returns the key of the step states of one phase claim: the job ID
// and the phase name, joined with a dot. Each part has 1 to 128 ASCII
// letters, digits, '-' or '_', so the key is one safe directory name and two
// claims never share a key.
func ClaimKey(jobID, phase string) (string, error) {
	if !validClaimPart(jobID) || !validClaimPart(phase) {
		return "", ErrStepStateClaim
	}

	return jobID + "." + phase, nil
}

// validClaimPart reports whether s is a job ID or a phase name that ClaimKey
// accepts.
func validClaimPart(s string) bool {
	if s == "" || len(s) > maxClaimPart {
		return false
	}

	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}

	return true
}

// validClaimKey reports whether key has the form that ClaimKey returns.
func validClaimKey(key string) bool {
	jobID, phase, ok := strings.Cut(key, ".")

	return ok && validClaimPart(jobID) && validClaimPart(phase)
}

// StepState is the durable local state of one step. After a restart the
// launcher reads it, starts no step twice, and reports the stored exit once.
type StepState struct {
	// Claim is the claim key of the phase that ran the step.
	Claim      string    `json:"claim"`
	Name       string    `json:"name"`
	State      string    `json:"state"`
	ExitCode   int       `json:"exitCode"`
	StartedAt  time.Time `json:"startedAt"`
	FinishedAt time.Time `json:"finishedAt"`
	LogChunks  int       `json:"logChunks"`
	LogSHA256  string    `json:"logSha256"`
	// NextLogSeq is the sequence number of the next log chunk.
	NextLogSeq int `json:"nextLogSeq"`
	// Pid is the ID of the first process of the step, which leads the
	// process group of the step, while the step runs; 0 when no process
	// runs.
	Pid int `json:"pid"`
	// Reported is true after the server stored the exit of the step.
	Reported bool `json:"reported"`
}

// StepStore keeps one state file for each step of each claim in one
// directory, as <claim>/<step>.json. Only this type reads or writes the state
// files.
type StepStore struct {
	dir string
}

// NewStepState returns the store of the directory dir. It creates no file.
func NewStepState(dir string) *StepStore {
	return &StepStore{dir: dir}
}

// stepFileName returns the name of the state file of a step of a claim.
func stepFileName(claim, name string) string {
	return claim + "/" + name + ".json"
}

// Load returns the state of the step name of the claim key claim. It wraps
// os.ErrNotExist when the step has no state file, and fails closed on a
// claim, a name or a file that is not valid.
func (s *StepStore) Load(claim, name string) (StepState, error) {
	// Defense in depth: the caller makes the claim key with ClaimKey; this
	// check stays so that a hostile claim never reaches a path.
	if !validClaimKey(claim) {
		return StepState{}, ErrStepStateClaim
	}

	// Defense in depth: the caller checks the step name; this check stays so
	// that a hostile name never reaches a path.
	if !job.ValidStepName(name) {
		return StepState{}, ErrStepStateName
	}

	root, err := s.open(claim)
	if err != nil {
		return StepState{}, err
	}

	data, readErr := readLimited(root, stepFileName(claim, name))

	if closeErr := root.Close(); closeErr != nil && readErr == nil {
		return StepState{}, fmt.Errorf("close the step state directory: %w", closeErr)
	}

	if readErr != nil {
		return StepState{}, readErr
	}

	st, err := decodeStepState(data)
	if err != nil {
		return StepState{}, err
	}

	// Defense in depth: the path of the file names the claim and the step; a
	// state file is untrusted input, so this check stays so that a file that
	// another claim or another step wrote is never used.
	if st.Claim != claim {
		return StepState{}, fmt.Errorf("%w: the file belongs to another claim", ErrStepStateInvalid)
	}

	if st.Name != name {
		return StepState{}, fmt.Errorf("%w: the file belongs to another step", ErrStepStateInvalid)
	}

	if st.Pid < 0 {
		return StepState{}, fmt.Errorf("%w: the process ID is negative", ErrStepStateInvalid)
	}

	return st, nil
}

// decodeStepState decodes one JSON object of a state file and refuses an
// unknown field or data after the object.
func decodeStepState(data []byte) (StepState, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var st StepState
	if err := dec.Decode(&st); err != nil {
		return StepState{}, fmt.Errorf("%w: decode: %w", ErrStepStateInvalid, err)
	}

	if dec.More() {
		return StepState{}, fmt.Errorf("%w: data after the state", ErrStepStateInvalid)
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
	if !validClaimKey(st.Claim) {
		return ErrStepStateClaim
	}

	if !job.ValidStepName(st.Name) {
		return ErrStepStateName
	}

	switch st.State {
	case StepStarting, StepRunning, StepDone:
	default:
		return fmt.Errorf("%w: the state is not known", ErrStepStateInvalid)
	}

	if st.Pid < 0 {
		return fmt.Errorf("%w: the process ID is negative", ErrStepStateInvalid)
	}

	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode the step state: %w", err)
	}

	root, err := s.open(st.Claim)
	if err != nil {
		return err
	}

	writeErr := writeAtomic(root, stepFileName(st.Claim, st.Name), data)

	if err := root.Close(); err != nil && writeErr == nil {
		return fmt.Errorf("close the step state directory: %w", err)
	}

	return writeErr
}

// open opens the directory of the store as a root, and creates it and the
// directory of the claim key claim in it first.
func (s *StepStore) open(claim string) (*os.Root, error) {
	if err := os.MkdirAll(s.dir, launcher.ModeDir); err != nil {
		return nil, fmt.Errorf("create the step state directory: %w", err)
	}

	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, fmt.Errorf("open the step state directory: %w", err)
	}

	if err := root.Mkdir(claim, launcher.ModeDir); err != nil && !errors.Is(err, os.ErrExist) {
		if closeErr := root.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}

		return nil, fmt.Errorf("create the claim directory of the step state: %w", err)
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
