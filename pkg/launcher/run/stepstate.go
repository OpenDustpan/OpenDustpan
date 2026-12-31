package run

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// The states of a local step state file.
const (
	stepStarting = "starting"
	stepRunning  = "running"
	stepDone     = "done"
)

// Limits and modes of the state files.
const (
	stepStateMode       = 0o600
	stepStateTempSuffix = ".tmp"
	sha256HexLength     = 64
	bootIDMaxLength     = 64
	minStatFields       = 20
	startFieldIndex     = 19
	groupFieldIndex     = 2
	sessionFieldIndex   = 3
	// maxStepStateBytes bounds a state file. A valid state holds a few
	// hundred bytes; the reason text is the longest field.
	maxStepStateBytes = 64 * 1024
)

// Step state errors.
var (
	// ErrStepID reports a step name that the store must not use as a file
	// name. The name rule is the rule of job.ValidStepName.
	ErrStepID = errors.New("the step ID is not valid")
	// ErrStepState reports a step state file that holds a value that the
	// launcher did not store.
	ErrStepState = errors.New("the local step state is not valid")
)

// StepState is the durable state of one step. The launcher stores it in the
// steps directory of its work directory, one file for each step.
type StepState struct {
	Name        string `json:"name"`
	State       string `json:"state"`
	ExitCode    int    `json:"exitCode"`
	Reason      string `json:"reason,omitempty"`
	StartedAt   string `json:"startedAt,omitempty"`
	FinishedAt  string `json:"finishedAt,omitempty"`
	NextLogSeq  int    `json:"nextLogSeq"`
	LogChunks   int    `json:"logChunks"`
	LogSHA256   string `json:"logSha256,omitempty"`
	LogNotStore bool   `json:"logNotStored,omitempty"`
	Pid         int    `json:"pid,omitempty"`
	PidStart    string `json:"pidStart,omitempty"`
	BootID      string `json:"bootID,omitempty"`
	// Sid is the session of the leader of the step. The step starts in its
	// own session, so Sid is zero or the same as Pid, in every state. A
	// restart uses it as a second fact when it judges a member of the group.
	Sid      int  `json:"sid,omitempty"`
	Reported bool `json:"reported,omitempty"`
	// CleanupMode is the cleanup mode that the step ended with, and
	// SweepFailure the reason of a failed sweep. A restart reports them.
	CleanupMode  protocol.CleanupMode  `json:"cleanupMode,omitempty"`
	SweepFailure protocol.SweepFailure `json:"sweepFailure,omitempty"`
	// UnstoredState is the recovery file fact of a changing step. A restart
	// reports it with the finish of the phase.
	UnstoredState *protocol.UnstoredState `json:"unstoredState,omitempty"`
}

// The operations of the store that a test can fail.
const (
	opLoad       = "load"
	opStore      = "store"
	opWrite      = "write"
	opSync       = "sync"
	opClose      = "close"
	opRename     = "rename"
	opRemoveTemp = "remove-temp"
	opCloseRoot  = "close-root"
)

// StepStore keeps the local step state files inside one directory. Every
// file call goes through the os.Root of that directory, and every name is
// checked with job.ValidStepName first. One lock serializes the calls: the
// start of a step and its log sink write the state of the same step at the
// same time, and a shared temporary file name or a lost update would break
// both.
type StepStore struct {
	root  *os.Root
	fault func(op string) error
	mu    sync.Mutex
}

// NewStepState returns the store of the step state files in root. The caller
// owns root and closes it after the store.
func NewStepState(root *os.Root) *StepStore {
	return &StepStore{root: root, fault: nil, mu: sync.Mutex{}}
}

// Close closes the root of the store.
func (s *StepStore) Close() error {
	if s == nil || s.root == nil {
		return fmt.Errorf("%w: the store has no directory", ErrStepState)
	}

	// The fault of a test stands for a close error of the root, which this
	// toolchain never returns. The root always closes, and an error is
	// returned and never dropped.
	if err := errors.Join(s.fail(opCloseRoot), s.root.Close()); err != nil {
		return fmt.Errorf("close the step state root: %w", err)
	}

	return nil
}

// Path returns the path of the state file of the step called name. The
// refusal text of a step names it, so that an operator can delete it.
func (s *StepStore) Path(name string) string {
	if s == nil || s.root == nil {
		return name
	}

	return filepath.Join(s.root.Name(), name)
}

// Load reads the state of the step called name. A missing file returns an
// error that wraps os.ErrNotExist.
func (s *StepStore) Load(name string) (StepState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.loadLocked(name)
}

// Store writes the state of the step called name.
func (s *StepStore) Store(name string, st StepState) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.storeLocked(name, st)
}

// Remove removes the state file of the step called name. A missing file is
// not an error.
func (s *StepStore) Remove(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	file, err := s.fileName(name)
	if err != nil {
		return err
	}

	if err = s.root.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the state of step %q: %w", name, err)
	}

	return nil
}

// modify reads the state of name, changes it and writes it, with no other
// call of the store in between. A change that fails writes nothing.
func (s *StepStore) modify(name string, change func(*StepState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.loadLocked(name)
	if err != nil {
		return err
	}

	if err := change(&st); err != nil {
		return err
	}

	return s.storeLocked(name, st)
}

// loadLocked reads the state of name. The caller holds mu.
func (s *StepStore) loadLocked(name string) (StepState, error) {
	if err := s.fail(opLoad); err != nil {
		return StepState{}, fmt.Errorf("read the state of step %q: %w", name, err)
	}

	file, err := s.fileName(name)
	if err != nil {
		return StepState{}, err
	}

	raw, err := s.readBounded(file)
	if err != nil {
		return StepState{}, fmt.Errorf("read the state of step %q: %w", name, err)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	// A field that this release does not know can change the meaning of the
	// state, so the read fails closed.
	dec.DisallowUnknownFields()

	var st StepState
	if err = dec.Decode(&st); err != nil {
		return StepState{}, fmt.Errorf("%w: step %q: %w", ErrStepState, name, err)
	}

	if err = st.validate(); err != nil {
		return StepState{}, fmt.Errorf("step %q: %w", name, err)
	}

	// Defense in depth: fileName checks the name of the path before the
	// store reads the file; this check stays so that a state file that
	// names another step cannot answer for the requested one.
	if st.Name != name {
		return StepState{}, fmt.Errorf("%w: step %q holds the name %q", ErrStepState, name, st.Name)
	}

	return st, nil
}

// readBounded reads the state file called file. It reads at most
// maxStepStateBytes+1 bytes and refuses a larger file, so that a hostile
// file of any size never fills the memory of the launcher.
func (s *StepStore) readBounded(file string) ([]byte, error) {
	f, err := s.root.Open(file)
	if err != nil {
		return nil, fmt.Errorf("open the state file: %w", err)
	}

	raw, readErr := io.ReadAll(io.LimitReader(f, maxStepStateBytes+1))
	closeErr := f.Close()

	if readErr != nil {
		return nil, fmt.Errorf("read the state file: %w", readErr)
	}

	if closeErr != nil {
		return nil, fmt.Errorf("close the state file: %w", closeErr)
	}

	if len(raw) > maxStepStateBytes {
		return nil, fmt.Errorf("%w: the file holds more than %d bytes", ErrStepState, maxStepStateBytes)
	}

	return raw, nil
}

// storeLocked writes the state of name. The caller holds mu.
func (s *StepStore) storeLocked(name string, st StepState) error {
	if err := s.fail(opStore); err != nil {
		return fmt.Errorf("store the state of step %q: %w", name, err)
	}

	file, err := s.fileName(name)
	if err != nil {
		return err
	}

	st.Name = name
	if err = st.validate(); err != nil {
		return fmt.Errorf("step %q: %w", name, err)
	}

	return s.writeFile(file, st)
}

// writeFile writes st to the file named file below the root. It writes a
// temporary file, syncs it, and renames it over the state file, so that a
// crash leaves the old state or the new state and never half a state. It
// makes no ID check: the os.Root contains the path on its own. Only Store
// calls it with a name that fileName checked; a test calls it directly to
// prove the root layer alone.
func (s *StepStore) writeFile(file string, st StepState) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode the state of step %q: %w", st.Name, err)
	}

	tmp := file + stepStateTempSuffix

	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, stepStateMode)
	if err != nil {
		return fmt.Errorf("open the temporary state of step %q: %w", st.Name, err)
	}

	if writeErr := s.writeTemp(st.Name, tmp, f, raw); writeErr != nil {
		return writeErr
	}

	return s.renameTemp(st.Name, tmp, file)
}

// writeTemp writes raw to the temporary state file f, syncs it and closes
// it. A failed fault or file call closes f and removes the temporary file.
func (s *StepStore) writeTemp(name, tmp string, f *os.File, raw []byte) error {
	if err := s.writeAndSync(f, raw); err != nil {
		return s.failTemp(name, tmp, errors.Join(err, f.Close()))
	}

	if err := s.fail(opClose); err != nil {
		return s.failTemp(name, tmp, errors.Join(err, f.Close()))
	}

	if err := f.Close(); err != nil {
		return s.failTemp(name, tmp, err)
	}

	return nil
}

// writeAndSync writes raw to f and syncs it, with the fault of each call.
func (s *StepStore) writeAndSync(f *os.File, raw []byte) error {
	if err := s.fail(opWrite); err != nil {
		return err
	}

	if _, err := f.Write(raw); err != nil {
		return fmt.Errorf("write the temporary state: %w", err)
	}

	if err := s.fail(opSync); err != nil {
		return err
	}

	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync the temporary state: %w", err)
	}

	return nil
}

// renameTemp renames the temporary file over the state file, and removes the
// temporary file when the rename fails.
func (s *StepStore) renameTemp(name, tmp, file string) error {
	if err := s.fail(opRename); err != nil {
		return s.failTemp(name, tmp, err)
	}

	if err := s.root.Rename(tmp, file); err != nil {
		return s.failTemp(name, tmp, err)
	}

	return nil
}

// failTemp removes the temporary state file and returns cause.
func (s *StepStore) failTemp(name, tmp string, cause error) error {
	removeErr := s.fail(opRemoveTemp)
	if removeErr == nil {
		removeErr = s.root.Remove(tmp)
	}

	return fmt.Errorf("write the state of step %q: %w", name, errors.Join(cause, removeErr))
}

// fail returns the fault of op, or nil.
func (s *StepStore) fail(op string) error {
	if s.fault == nil {
		return nil
	}

	return s.fault(op)
}

// fileName returns the file name of the step name, or ErrStepID.
func (s *StepStore) fileName(name string) (string, error) {
	// Defense in depth: the caller checks the name of the step too; this
	// check stays so that a hostile name never reaches the file system.
	if !job.ValidStepName(name) {
		return "", fmt.Errorf("%w: %q", ErrStepID, name)
	}

	return name, nil
}

// validate checks the values of a state file. A value that the launcher did
// not store fails closed.
func (s StepState) validate() error {
	if err := s.validateNameState(); err != nil {
		return err
	}

	if err := s.validateLog(); err != nil {
		return err
	}

	if err := s.validateSweep(); err != nil {
		return err
	}

	if err := s.validateUnstoredState(); err != nil {
		return err
	}

	return s.validateProcess()
}

// validateUnstoredState checks the stored recovery file report. The step name,
// result, reason, size and SHA-256 must be values that the launcher reports.
func (s StepState) validateUnstoredState() error {
	if s.UnstoredState == nil {
		return nil
	}

	if s.UnstoredState.Step != s.Name {
		return fmt.Errorf("%w: recovery file report names step %q", ErrStepState, s.UnstoredState.Step)
	}

	report := job.UnstoredState{
		Step: s.UnstoredState.Step, Result: s.UnstoredState.Result, Reason: s.UnstoredState.Reason,
		Size: s.UnstoredState.Size, SHA256: s.UnstoredState.SHA256,
	}
	if err := report.Validate(); err != nil {
		return fmt.Errorf("%w: %w", ErrStepState, err)
	}

	return nil
}

// validateSweep checks the stored cleanup mode and sweep failure. Each is on
// an allowlist.
//
// Defense in depth: the server checks both values of a step end too, and the
// launcher stores only its own values; this check stays so that a state file
// that another release or a person wrote never reaches the step end.
func (s StepState) validateSweep() error {
	switch s.CleanupMode {
	case "", protocol.CleanupPID1, protocol.CleanupSubreaper, protocol.CleanupProcessGroup:
	default:
		return fmt.Errorf("%w: cleanup mode %q", ErrStepState, s.CleanupMode)
	}

	switch s.SweepFailure {
	case protocol.SweepFailureNone, protocol.SweepFailureSubreaper, protocol.SweepFailureSurvivor,
		protocol.SweepFailureCapRounds, protocol.SweepFailureCapTime, protocol.SweepFailureProc,
		protocol.SweepFailureHelper:
	default:
		return fmt.Errorf("%w: sweep failure %q", ErrStepState, s.SweepFailure)
	}

	return nil
}

// validateNameState checks the name, the state and the exit code.
func (s StepState) validateNameState() error {
	// Defense in depth: fileName calls the same check before the store opens
	// or writes a file, and the os.Root contains the path on its own; this
	// check stays so that a decoded state file with a hostile name is
	// refused even when a caller skips fileName.
	if !job.ValidStepName(s.Name) {
		return fmt.Errorf("%w: name %q", ErrStepID, s.Name)
	}

	switch s.State {
	case stepStarting, stepRunning, stepDone:
	default:
		return fmt.Errorf("%w: state %q", ErrStepState, s.State)
	}

	if s.ExitCode < -1 || s.ExitCode > 255 {
		return fmt.Errorf("%w: exit code %d", ErrStepState, s.ExitCode)
	}

	return nil
}

// validateLog checks the log sequence, the count and the hash.
func (s StepState) validateLog() error {
	if s.NextLogSeq < 0 || s.LogChunks < 0 || s.NextLogSeq < s.LogChunks {
		return fmt.Errorf("%w: log sequence %d and %d chunks", ErrStepState, s.NextLogSeq, s.LogChunks)
	}

	if s.LogSHA256 != "" && !validSum(s.LogSHA256) {
		return fmt.Errorf("%w: log hash", ErrStepState)
	}

	return nil
}

// validateProcess checks the process identity of a running step.
func (s StepState) validateProcess() error {
	// A running step has a process. Pid 0 would make killGroup signal the
	// launcher's own process group, and a negative pid names no process.
	// The starting state has no process yet, so pid 0 is allowed there.
	//
	// Defense in depth: endOrphan and send refuse a pid that is not
	// positive; this check stays so that a hostile state file cannot reach
	// either of them.
	if s.Pid < 0 || (s.State == stepRunning && s.Pid == 0) {
		return fmt.Errorf("%w: pid %d in state %q", ErrStepState, s.Pid, s.State)
	}

	// A running step with a process must name the boot and the start of that
	// process. Without them a restart cannot tell the process group of the
	// step from a group that has the same number.
	if s.State == stepRunning && (s.BootID == "" || s.PidStart == "" || s.Sid != s.Pid) {
		return fmt.Errorf("%w: the running step has no process identity", ErrStepState)
	}

	if s.BootID != "" && !validBootID(s.BootID) {
		return fmt.Errorf("%w: boot ID", ErrStepState)
	}

	if err := s.validateSession(); err != nil {
		return err
	}

	return s.validatePidStart()
}

// validateSession checks the stored session of a step.
func (s StepState) validateSession() error {
	// The leader of a step leads its own session, so a stored session is the
	// stored pid in every state. A state with a session that is not its pid
	// is refused, also a done state: no later code may judge a group by it.
	//
	// Defense in depth: endOrphan checks the same fact before it judges a
	// group, and onStart stores only a leader of its own session; this check
	// stays so that a state file that another release or a person wrote
	// never keeps a session that no step process has.
	if s.Sid < 0 || (s.Sid != 0 && s.Sid != s.Pid) {
		return fmt.Errorf("%w: session %d for pid %d", ErrStepState, s.Sid, s.Pid)
	}

	return nil
}

// validatePidStart checks the stored start of the process of a step.
func (s StepState) validatePidStart() error {
	if s.PidStart == "" {
		return nil
	}

	boot, ok := bootIDIn(s.PidStart)
	if !ok || !validPidStart(s.PidStart) {
		return fmt.Errorf("%w: process start", ErrStepState)
	}

	if s.BootID != "" && s.BootID != boot {
		return fmt.Errorf("%w: process start boot ID", ErrStepState)
	}

	return nil
}

// validSum reports whether s is a lowercase hex SHA-256.
func validSum(s string) bool {
	if len(s) != sha256HexLength {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}

	return true
}

// validBootID reports whether s is a boot ID: 1 to 64 lowercase hex digits
// and hyphens. A slash or a dot would change the meaning of a path or a
// file name, so the check refuses both.
func validBootID(s string) bool {
	if s == "" || len(s) > bootIDMaxLength {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && c != '-' {
			return false
		}
	}

	return true
}

// bootIDIn returns the boot ID of the stored process start, which has the
// form "<boot ID>:<start time>".
func bootIDIn(pidStart string) (string, bool) {
	boot, _, ok := strings.Cut(pidStart, ":")
	if !ok || !validBootID(boot) {
		return "", false
	}

	return boot, true
}

// startTimeIn returns the start time of a stored process start.
func startTimeIn(pidStart string) (uint64, bool) {
	if !validPidStart(pidStart) {
		return 0, false
	}

	_, start, _ := strings.Cut(pidStart, ":")

	return parseStartTime(start)
}

// parseStartTime parses the start time of a process, a decimal number.
func parseStartTime(start string) (uint64, bool) {
	n, err := strconv.ParseUint(start, 10, 64)

	return n, err == nil
}

// validPidStart reports whether pidStart has the form "<boot ID>:<digits>":
// a start time is a decimal number.
func validPidStart(pidStart string) bool {
	_, start, ok := strings.Cut(pidStart, ":")
	if !ok || start == "" {
		return false
	}

	for i := range len(start) {
		if start[i] < '0' || start[i] > '9' {
			return false
		}
	}

	return true
}

// processIdentity is the identity of one process: the boot and the start
// time that tell it from a process with the same ID after a restart, and its
// process group.
type processIdentity struct {
	bootID  string
	start   string
	group   int
	session int
}

// readProcessIdentity reads the identity of pid from /proc.
func readProcessIdentity(pid int) (processIdentity, error) {
	// Defense in depth: readStat refuses the same ids, and the
	// step that starts a process names a pid from the kernel; this check
	// stays so that a caller cannot read the identity of the launcher's own
	// process group.
	if pid <= 0 {
		return processIdentity{}, fmt.Errorf("%w: the process ID %d is not positive", ErrStepState, pid)
	}

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return processIdentity{}, fmt.Errorf("read the boot ID: %w", err)
	}

	bootID, err := parseBootID(boot)
	if err != nil {
		return processIdentity{}, err
	}

	root, err := os.OpenRoot("/proc")
	if err != nil {
		return processIdentity{}, fmt.Errorf("open /proc: %w", err)
	}

	ident, readErr := identityIn(root, bootID, pid)

	closeErr := root.Close()
	if readErr != nil {
		return processIdentity{}, readErr
	}

	if closeErr != nil {
		return processIdentity{}, fmt.Errorf("close /proc: %w", closeErr)
	}

	return ident, nil
}

// identityIn reads the identity of pid from its stat file below root. A
// group that is not positive is not an identity that the launcher can use to
// end a group, so the read refuses it. A scan of the other processes skips
// such a stat file instead.
func identityIn(root *os.Root, bootID string, pid int) (processIdentity, error) {
	info, err := readStat(root, pid)
	if err != nil {
		return processIdentity{}, err
	}

	if info.group <= 0 {
		return processIdentity{}, fmt.Errorf("%w: process group %d of pid %d", ErrStepState, info.group, pid)
	}

	return processIdentity{bootID: bootID, start: info.start, group: info.group, session: info.session}, nil
}

// parseBootID returns the boot ID in the file of the kernel, or ErrStepState
// when it is not an allowlisted boot ID.
func parseBootID(raw []byte) (string, error) {
	// Defense in depth: the boot ID comes from the kernel, and the state
	// file checks the boot ID that it reads again; this check stays so that
	// a hostile value in the kernel file cannot reach a state file or a
	// process start.
	bootID := strings.TrimSpace(string(raw))
	if !validBootID(bootID) {
		return "", fmt.Errorf("%w: boot ID", ErrStepState)
	}

	return bootID, nil
}

// statInfo holds the fields of a stat file that the launcher uses.
type statInfo struct {
	group   int
	session int
	start   string
}

// readStat reads the process group, the session and the start time of pid
// from its stat file below root.
func readStat(root *os.Root, pid int) (statInfo, error) {
	// Defense in depth: readProcessIdentity and scanGroupMembers skip a pid
	// that is not positive; this check stays so that a new caller cannot
	// read the stat of the launcher's own process group.
	if pid <= 0 {
		return statInfo{group: 0, session: 0, start: ""}, fmt.Errorf("%w: pid %d", ErrStepState, pid)
	}

	raw, err := settledStat(func() ([]byte, error) { return root.ReadFile(strconv.Itoa(pid) + "/stat") })
	if err != nil {
		return statInfo{group: 0, session: 0, start: ""}, fmt.Errorf("read the stat of pid %d: %w", pid, err)
	}

	info, ok := parseStat(raw)
	if !ok {
		return statInfo{group: 0, session: 0, start: ""}, fmt.Errorf("%w: stat of pid %d", ErrStepState, pid)
	}

	return info, nil
}

const (
	// statReads bounds the reads of one stat file that shows a task in removal,
	// so the wait for one file ends after about 100 ms with no context.
	statReads = 100
	// statReadPause is the time between two of these reads.
	statReadPause = time.Millisecond
)

// settledStat reads a stat file with read. While the file shows a task that
// the kernel removes, it reads the file again, because one such read does not
// say that the process has ended: when a second thread calls exec, the kernel
// removes the first thread and the process continues with the same pid. The
// next read then gives the process, or the error of a pid that does not exist.
// After statReads reads it returns the last content, and parseStat refuses it:
// the caller fails and never skips a process that can run.
func settledStat(read func() ([]byte, error)) ([]byte, error) {
	raw, err := read()
	if err != nil || !inRemoval(raw) {
		return raw, err
	}

	pause := time.NewTicker(statReadPause)
	defer pause.Stop()

	for i := 1; i < statReads && err == nil && inRemoval(raw); i++ {
		<-pause.C

		raw, err = read()
	}

	return raw, err
}

// inRemoval reports whether raw is the stat file of a task that the kernel
// removes at this moment. The kernel then writes -1 for the process group and
// also for the session. One field of -1 alone is not this case.
func inRemoval(raw []byte) bool {
	_, tail, found := strings.CutLast(string(raw), ")")
	if !found {
		return false
	}

	fields := strings.Fields(tail)

	return len(fields) >= minStatFields && fields[groupFieldIndex] == "-1" && fields[sessionFieldIndex] == "-1"
}

// parseStat returns the process group, the session and the start time of a
// stat file.
func parseStat(raw []byte) (statInfo, bool) {
	i := bytes.LastIndexByte(raw, ')')
	if i < 0 || i+1 >= len(raw) {
		return statInfo{group: 0, session: 0, start: ""}, false
	}

	fields := strings.Fields(string(raw[i+1:]))
	// fields[0] is the state, fields[groupFieldIndex] the process group,
	// and fields[startFieldIndex] the start time of the process.
	if len(fields) < minStatFields {
		return statInfo{group: 0, session: 0, start: ""}, false
	}

	// A process of another namespace, such as pid 1 of a container or a
	// kernel thread, has the group 0. The stat file is valid: the caller
	// decides what a group of 0 means.
	group, err := strconv.Atoi(fields[groupFieldIndex])
	if err != nil || group < 0 {
		return statInfo{group: 0, session: 0, start: ""}, false
	}

	// A session below 0 is no session. A session of 0 is valid here, as for
	// the group: the caller decides what it means.
	session, err := strconv.Atoi(fields[sessionFieldIndex])
	if err != nil || session < 0 {
		return statInfo{group: 0, session: 0, start: ""}, false
	}

	start := fields[startFieldIndex]
	if !validPidStart(":" + start) {
		return statInfo{group: 0, session: 0, start: ""}, false
	}

	return statInfo{group: group, session: session, start: start}, true
}

// processGone reports whether err says that the process of a stat read has
// ended: the file is gone (ENOENT), or the kernel says that the process is
// gone (ESRCH, "no such process"), which it does for a process that ended
// between the list of /proc and the read of its stat. Any other error is a
// failed read and is not "gone".
func processGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// scanGroupMembers returns the process IDs of root whose process group is
// pgid. A failed read of a stat file fails the whole scan: a partial list
// could let an orphan run. A process that ended during the scan is skipped.
func scanGroupMembers(root *os.Root, pgid int) ([]int, error) {
	// Defense in depth: endOrphan checks the stored pid; this check stays so
	// that a caller cannot scan the launcher's own process group. The scan
	// fails and never answers with an empty list for a group that it did not
	// scan.
	if pgid <= 0 {
		return nil, fmt.Errorf("%w: process group %d", ErrStepState, pgid)
	}

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("scan the process group %d: %w", pgid, err)
	}

	members := make([]int, 0, len(entries))

	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		// Defense in depth: readStat refuses a pid that is not
		// positive; this check stays so that a bad directory name never
		// reaches the read. It does not rely on that check.
		if pid <= 0 {
			continue
		}

		info, err := readStat(root, pid)
		if err != nil {
			if processGone(err) {
				continue
			}

			return nil, err
		}

		if info.group == pgid {
			members = append(members, pid)
		}
	}

	return members, nil
}
