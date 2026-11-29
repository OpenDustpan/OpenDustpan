package run

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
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
	// ErrStepID reports a step name for which job.ValidStepName returns
	// false.
	ErrStepID = errors.New("the step name is not valid")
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
	// PidStart is the start identity of the process Pid: the boot ID of the
	// host and the start time of the process, as processStart returns it. It
	// is empty when the host gives no start identity.
	PidStart string `json:"pidStart"`
	// Reported is true after the server stored the exit of the step.
	Reported bool `json:"reported"`
}

// StepStore keeps one state file for each step of each claim in one
// directory, as <claim>/<step>.json. Only this type reads or writes the state
// files, and it does so through the os.Root of the directory only.
type StepStore struct {
	root *os.Root
	// mu makes each Save and each Update one write at a time: the log stream
	// and the step run both change a state.
	mu sync.Mutex
}

// NewStepState returns the store of the directory that root holds. It creates
// no file. The store owns root: Close closes it.
func NewStepState(root *os.Root) *StepStore {
	return &StepStore{root: root, mu: sync.Mutex{}}
}

// Close closes the root of the store.
func (s *StepStore) Close() error {
	if err := s.root.Close(); err != nil {
		return fmt.Errorf("close the step state directory: %w", err)
	}

	return nil
}

// Update loads the state of the step name of the claim key claim, applies
// change to it and saves it, as one write at a time.
func (s *StepStore) Update(claim, name string, change func(*StepState)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.Load(claim, name)
	if err != nil {
		return err
	}

	change(&st)

	return s.writeLocked(st)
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
	// that a hostile name never reaches a path. It does not rely on the
	// os.Root, which contains the path too.
	if !job.ValidStepName(name) {
		return StepState{}, ErrStepID
	}

	if err := s.makeClaimDir(claim); err != nil {
		return StepState{}, err
	}

	data, err := readLimited(s.root, stepFileName(claim, name))
	if err != nil {
		return StepState{}, err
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

	if !validPidStart(st.PidStart) {
		return StepState{}, fmt.Errorf("%w: the start identity of the process is not valid", ErrStepStateInvalid)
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
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writeLocked(st)
}

// writeLocked writes the state st. The caller holds mu.
func (s *StepStore) writeLocked(st StepState) error {
	// Defense in depth: the callers build the claim key with ClaimKey, which
	// checks the job ID and the phase; this check stays so that a new caller
	// cannot skip it. It does not rely on the callers or on the os.Root.
	if !validClaimKey(st.Claim) {
		return ErrStepStateClaim
	}

	// Defense in depth: the caller checks the step name; this check stays so
	// that a hostile name never reaches a path. It does not rely on the
	// os.Root, which contains the path too.
	if !job.ValidStepName(st.Name) {
		return ErrStepID
	}

	switch st.State {
	case StepStarting, StepRunning, StepDone:
	default:
		return fmt.Errorf("%w: the state is not known", ErrStepStateInvalid)
	}

	if st.Pid < 0 {
		return fmt.Errorf("%w: the process ID is negative", ErrStepStateInvalid)
	}

	if !validPidStart(st.PidStart) {
		return fmt.Errorf("%w: the start identity of the process is not valid", ErrStepStateInvalid)
	}

	data, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode the step state: %w", err)
	}

	if err := s.makeClaimDir(st.Claim); err != nil {
		return err
	}

	return writeAtomic(s.root, stepFileName(st.Claim, st.Name), data)
}

// makeClaimDir makes the directory of the claim key claim in the root of the
// store. A directory that exists is not an error.
func (s *StepStore) makeClaimDir(claim string) error {
	if err := s.root.Mkdir(claim, launcher.ModeDir); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create the claim directory of the step state: %w", err)
	}

	return nil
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

// The bounds of a start identity of a process.
const (
	maxBootID    = 36
	maxStartTick = 20
)

// errProcessStartUnknown reports a host that gives no start identity of a
// process, because it has no /proc file system.
var errProcessStartUnknown = errors.New("the host gives no start identity of a process")

// validPidStart reports whether s is empty or has the form
// "<boot ID>/<start ticks>" that processIdent.identity returns.
func validPidStart(s string) bool {
	if s == "" {
		return true
	}

	boot, ticks, ok := strings.Cut(s, "/")

	return ok && validBootID(boot) && validTicks(ticks)
}

// validBootID reports whether s is a boot ID: 1 to 36 lowercase hex digits
// or '-'.
func validBootID(s string) bool {
	if s == "" || len(s) > maxBootID {
		return false
	}

	for _, c := range []byte(s) {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c == '-':
		default:
			return false
		}
	}

	return true
}

// validTicks reports whether s is a start time: 1 to 20 decimal digits.
func validTicks(s string) bool {
	if s == "" || len(s) > maxStartTick {
		return false
	}

	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
	}

	return true
}

// processIdent reads the start identity of a process on the host.
type processIdent struct {
	// boot returns the boot ID of the host.
	boot func() (string, error)
	// start returns the start time of the process pid. It wraps
	// os.ErrNotExist when no process has the ID pid.
	start func(pid int) (string, error)
}

// hostProcesses returns the processIdent of the /proc file system of the
// host.
func hostProcesses() processIdent {
	return processIdent{boot: procBootID, start: procStartTicks}
}

// identity returns the start identity of the process pid, as
// "<boot ID>/<start ticks>".
func (p processIdent) identity(pid int) (string, error) {
	boot, err := p.boot()
	if err != nil {
		return "", err
	}

	ticks, err := p.start(pid)
	if err != nil {
		return "", err
	}

	return boot + "/" + ticks, nil
}

// ownsGroup reports whether the process group pid is still the group of the
// step whose first process had the start identity stored. When it is not, it
// also returns the reason. It fails closed: on an empty or unknown identity,
// or on an error, the group is not the group of the step.
func (p processIdent) ownsGroup(pid int, stored string) (bool, string) {
	// Defense in depth: endOrphan checks the process ID too; this check stays
	// so that a new caller cannot signal a group with no valid process ID. It
	// does not rely on endOrphan.
	if pid <= 0 {
		return false, "the step state holds no process ID"
	}

	// Defense in depth: Load refuses a state file with a start identity that
	// is not valid; this check stays so that a new caller cannot signal a
	// group with an identity that was not read from the host.
	if stored == "" || !validPidStart(stored) {
		return false, "the step state holds no start identity of the process"
	}

	storedBoot, storedTicks, _ := strings.Cut(stored, "/")

	boot, err := p.boot()
	if err != nil {
		return false, "the boot ID of the host cannot be read: " + err.Error()
	}

	if boot != storedBoot {
		// A restart of the host ended all processes of the step.
		return false, "the host restarted after the step started"
	}

	ticks, err := p.start(pid)

	switch {
	case errors.Is(err, os.ErrNotExist):
		// Fail closed: the first process ended, so the launcher cannot prove
		// that a group with the ID pid is still the group of the step. When the
		// group has no process left, the host can give the ID to a new process
		// that makes its own group.
		return false, "the first process of the step ended; its group cannot be identified"
	case err != nil:
		return false, "the start time of the process cannot be read: " + err.Error()
	case ticks != storedTicks:
		return false, "the process ID belongs to another process now"
	default:
		return true, ""
	}
}

// procRoot opens the /proc file system as a root. It wraps
// errProcessStartUnknown when the host has none.
func procRoot() (*os.Root, error) {
	root, err := os.OpenRoot("/proc")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errProcessStartUnknown, err)
	}

	return root, nil
}

// procBootID returns the boot ID of the host from /proc.
func procBootID() (string, error) {
	root, err := procRoot()
	if err != nil {
		return "", err
	}

	boot, readErr := bootIDIn(root)

	if closeErr := root.Close(); closeErr != nil && readErr == nil {
		return "", fmt.Errorf("%w: close /proc: %w", errProcessStartUnknown, closeErr)
	}

	return boot, readErr
}

// bootIDIn returns the boot ID of the host from proc, the root of a /proc
// file system. A boot ID that is not valid is an error.
func bootIDIn(proc *os.Root) (string, error) {
	data, err := proc.ReadFile("sys/kernel/random/boot_id")
	if err != nil {
		return "", fmt.Errorf("%w: read the boot ID: %w", errProcessStartUnknown, err)
	}

	boot := strings.TrimSpace(string(data))
	// The boot ID goes into the step state and is compared after a restart:
	// a value from the file that is not a boot ID is refused, not changed.
	if !validBootID(boot) {
		return "", fmt.Errorf("%w: the boot ID is not valid", errProcessStartUnknown)
	}

	return boot, nil
}

// statStartField is the index of the start time in the fields of
// /proc/<pid>/stat after the name of the process: the start time is field 22,
// and the fields after the name start at field 3.
const statStartField = 22 - 3

// procStartTicks returns the start time of the process pid from
// /proc/<pid>/stat, in clock ticks after the boot.
func procStartTicks(pid int) (string, error) {
	// Defense in depth: ownsGroup and Load do not rely on this check; it
	// stays so that /proc is never read with a non-positive process ID.
	if pid <= 0 {
		return "", fmt.Errorf("%w: the process ID %d is not valid", ErrStepStateInvalid, pid)
	}

	root, err := procRoot()
	if err != nil {
		return "", err
	}

	data, readErr := root.ReadFile(strconv.Itoa(pid) + "/stat")

	if closeErr := root.Close(); closeErr != nil && readErr == nil {
		readErr = closeErr
	}

	if readErr != nil {
		return "", fmt.Errorf("read the start time of the process: %w", readErr)
	}

	return statStartTicks(data)
}

// statStartTicks returns the start time from data, the content of a
// /proc/<pid>/stat file. Content with no name, too few fields or a start time
// that is not decimal digits is an error.
func statStartTicks(data []byte) (string, error) {
	// The name of the process can hold spaces and ')': the fields start after
	// the last ')'.
	_, rest, found := bytes.CutLast(data, []byte(")"))
	if !found {
		return "", fmt.Errorf("%w: the process status has no name", ErrStepStateInvalid)
	}

	fields := strings.Fields(string(rest))
	if len(fields) <= statStartField || !validTicks(fields[statStartField]) {
		return "", fmt.Errorf("%w: the process status has no start time", ErrStepStateInvalid)
	}

	return fields[statStartField], nil
}
