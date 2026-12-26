package run

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// setupIdentity checks the step user and the capabilities of the launcher, and
// makes the step root in the memory volume directory. It runs before the work
// directory is prepared and before the session exchange. It returns an exit
// code other than launcher.ExitOK for a refusal.
func (r *phaseRun) setupIdentity(ctx context.Context) launcher.ExitCode {
	caps, readErr := r.cfg.Capabilities()
	if readErr != nil {
		r.log.WarnContext(ctx, "read the capabilities of the launcher", slog.Any("error", readErr))

		return launcher.ExitSandbox
	}

	self, err := processOwner()
	if err != nil {
		r.log.WarnContext(ctx, "read the user of the launcher", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	// The two directories matter for a step user only: the checks of the
	// identity read them then. A failed Stat of the work directory is a refusal
	// of that check, and prepareDirs reports it for the user of the launcher.
	work, workErr := os.Stat(r.cfg.WorkDir)
	volume, volumeErr := os.Lstat(r.cfg.SecretsDir)

	if r.cfg.StepUser != nil && (workErr != nil || volumeErr != nil) {
		r.log.WarnContext(ctx, "read the directories of the step user",
			slog.Any("error", errors.Join(workErr, volumeErr)))

		return launcher.ExitSandbox
	}

	id, err := newStepIdentity(r.cfg.StepUser, self, caps, work, volume)
	if err != nil {
		r.log.WarnContext(ctx, "check the user and the capabilities of the launcher", slog.Any("error", err))

		return exitFor(err)
	}

	if code := r.recheckCapabilities(ctx, &id); code != launcher.ExitOK {
		return code
	}

	if r.cfg.childExe != "" {
		id.exe = r.cfg.childExe
	}

	r.identity = id

	if id.hasStepUser() {
		r.log.InfoContext(ctx, "steps run as a step user",
			slog.Uint64("uid", uint64(id.owner().UID)), slog.Uint64("gid", uint64(id.owner().GID)))
	} else {
		r.log.InfoContext(ctx, "steps run as the launcher user",
			slog.Uint64("uid", uint64(self.UID)), slog.Uint64("gid", uint64(self.GID)))
	}

	return r.openStepRoot(ctx)
}

// openStepRoot makes the step root and opens it.
func (r *phaseRun) openStepRoot(ctx context.Context) launcher.ExitCode {
	random := r.cfg.stepRootRandom
	if random == nil {
		random = rand.Reader
	}

	stepRoot, err := r.identity.makeStepRoot(r.cfg.SecretsDir, random)
	if err != nil {
		r.log.WarnContext(ctx, "make the step root", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	r.stepRoot = stepRoot

	root, err := os.OpenRoot(stepRoot)
	if err != nil {
		r.log.WarnContext(ctx, "open the step root", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	r.stepRootDir = root

	return launcher.ExitOK
}

// closeStepRoot closes the step root and removes it. A failure gives a log line
// and the exit code launcher.ExitSandbox.
func (r *phaseRun) closeStepRoot(ctx context.Context) launcher.ExitCode {
	code := launcher.ExitOK

	if r.stepRootDir != nil {
		if err := r.stepRootDir.Close(); err != nil {
			r.log.WarnContext(ctx, "close the step root", slog.Any("error", err))
		}
	}

	if r.stepRoot != "" {
		if err := removeStepRoot(r.stepRoot); err != nil {
			r.log.WarnContext(ctx, "remove the step root", slog.Any("error", err))

			code = launcher.ExitSandbox
		}
	}

	return code
}

// beginStepDir makes the directory of the step with the index i in the step
// root. A failure is a refusal of the step.
func (r *phaseRun) beginStepDir(i int) error {
	name, err := stepDirName(i)
	if err != nil {
		return err
	}

	return r.makeStepDir(name)
}

// makeStepDir makes the directory name in the step root for the step that runs.
func (r *phaseRun) makeStepDir(name string) error {
	err := r.identity.mkdir(r.stepRootDir, name)
	if err != nil {
		return err
	}

	info, err := r.stepRootDir.Lstat(name)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStepOwner, err)
	}

	r.stepDirPath, r.stepDirInfo = filepath.Join(r.stepRoot, name), info

	return nil
}

// endStepDir removes the directory of the step with the index i. A failed
// removal starts no later step. A step can move its directory, or an entry of it,
// into the step root, where the next step could read it. So the removal fails also
// when the directory at the name is not the one that the launcher made, and when
// the step root holds an entry after it.
func (r *phaseRun) endStepDir(i int) error {
	name, err := stepDirName(i)
	if err != nil {
		return err
	}

	return r.removeStepDir(name)
}

// removeStepDir removes the directory name of the step that ran, with the checks
// of endStepDir.
func (r *phaseRun) removeStepDir(name string) error {
	made := r.stepDirInfo
	r.stepDirPath, r.stepDirInfo = "", nil

	err := checkSameDir(r.stepRootDir, name, made)
	if err != nil {
		// What is at the name now goes all the same.
		return errors.Join(err, r.identity.remove(r.stepRootDir, name))
	}

	err = r.identity.remove(r.stepRootDir, name)
	if err != nil {
		return err
	}

	return checkEmptyRoot(r.stepRootDir)
}

// checkEmptyRoot checks that the step root holds no entry. The launcher owns the
// step root, and a step can add entries to it. The error does not name the entry:
// a step chose the name.
func checkEmptyRoot(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("%w: open the step root: %w", ErrStepDirRemove, err)
	}

	names, err := dir.Readdirnames(1)
	if cerr := dir.Close(); cerr != nil {
		return fmt.Errorf("%w: close the step root: %w", ErrStepDirRemove, cerr)
	}

	if len(names) != 0 {
		return fmt.Errorf("%w: the step left an entry in the step root", ErrStepDirRemove)
	}

	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: list the step root: %w", ErrStepDirRemove, err)
	}

	return nil
}

// checkSameDir checks that the entry name of root is the directory made.
//
// Defense in depth: checkEmptyRoot finds a directory that the step moved in the
// step root. This check finds also one that the step moved out of it. A new
// directory can get the inode of the one before, so this check is not enough
// alone.
func checkSameDir(root *os.Root, name string, made os.FileInfo) error {
	info, err := root.Lstat(name)
	if err != nil {
		return fmt.Errorf("%w: the step moved its directory: %w", ErrStepDirRemove, err)
	}

	if !os.SameFile(made, info) {
		return fmt.Errorf("%w: the step replaced its directory", ErrStepDirRemove)
	}

	return nil
}

// processOwner returns the user and the group of the launcher process.
func processOwner() (launcher.Owner, error) {
	uid, err := strconv.ParseUint(strconv.Itoa(os.Getuid()), 10, 32)
	if err != nil {
		return launcher.Owner{}, fmt.Errorf("read the user: %w", err)
	}

	gid, err := strconv.ParseUint(strconv.Itoa(os.Getgid()), 10, 32)
	if err != nil {
		return launcher.Owner{}, fmt.Errorf("read the group: %w", err)
	}

	return launcher.Owner{UID: uint32(uid), GID: uint32(gid)}, nil
}

// threadsDir lists the threads of the launcher.
const threadsDir = "/proc/self/task"

// ReadCapabilities reads the capability sets of every thread of the launcher.
// The sets belong to a thread, and a step forks from the thread that runs its
// goroutine, so the sets of one thread do not show what a step gets.
func ReadCapabilities() (runner.CapabilitySets, error) {
	return readThreadCapabilities(os.DirFS(threadsDir))
}

// readThreadCapabilities returns the sets that all threads in tasks have. It
// returns ErrThreadCapabilities when two threads have different sets or when
// tasks has no thread. A thread that ends during the read counts as no thread.
func readThreadCapabilities(tasks fs.FS) (runner.CapabilitySets, error) {
	threads, err := fs.ReadDir(tasks, ".")
	if err != nil {
		return runner.CapabilitySets{}, fmt.Errorf("list the threads of the launcher: %w", err)
	}

	var (
		all  runner.CapabilitySets
		read bool
	)

	for _, thread := range threads {
		status, err := fs.ReadFile(tasks, path.Join(thread.Name(), "status"))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue
		}

		if err != nil {
			return runner.CapabilitySets{}, fmt.Errorf("read the status of a thread: %w", err)
		}

		sets, err := runner.ReadCapabilitySets(string(status))
		if err != nil {
			return runner.CapabilitySets{}, fmt.Errorf("read the capability sets: %w", err)
		}

		if read && sets != all {
			return runner.CapabilitySets{}, fmt.Errorf("%w: thread %s differs", ErrThreadCapabilities, thread.Name())
		}

		all, read = sets, true
	}

	if !read {
		return runner.CapabilitySets{}, fmt.Errorf("%w: no thread to read", ErrThreadCapabilities)
	}

	return all, nil
}

// recheckCapabilities is the check of the capability rule before the first
// child or step. It returns ExitOK when the sets pass.
//
// Defense in depth: newStepIdentity checks the capability rule at the start of
// the launcher. This check reads the sets again, so that a change of the start
// check, or a change of the sets after it, cannot start a child of a launcher
// that keeps a capability. It does not rely on the start check. It keeps the
// reason text of the rule.
func (r *phaseRun) recheckCapabilities(ctx context.Context, id *stepIdentity) launcher.ExitCode {
	again, readErr := r.cfg.Capabilities()
	if readErr != nil {
		r.log.WarnContext(ctx, "read the capabilities of the launcher again", slog.Any("error", readErr))

		return launcher.ExitSandbox
	}

	var step *runner.StepUser
	if id.hasStepUser() {
		step = &runner.StepUser{UID: id.user.UID, GID: id.user.GID}
	}

	if capErr := runner.CheckLauncherCapabilities(again, step); capErr != nil {
		r.log.WarnContext(ctx, "check the capabilities of the launcher", slog.Any("error", capErr))

		return launcher.ExitSandbox
	}

	return launcher.ExitOK
}
