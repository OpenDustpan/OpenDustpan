package job

import (
	"fmt"
	"slices"
)

// FileSetAssignmentVersion is the first version that requires the launcher
// to download a file set or run variables before it starts a step.
const FileSetAssignmentVersion = 4

// FileSet identifies the uploaded files of a job. Sizes are in bytes
// before sealing. The job holds no file contents.
type FileSet struct {
	Digest       string
	ManifestSize int64
	TarSize      int64
	Limits       FileSetLimits
}

// FileSetLimits holds the effective byte and entry limits of the pool.
type FileSetLimits struct {
	Manifest int64
	Tar      int64
	Content  int64
	File     int64
	Entries  int
}

type runInputs struct {
	files     *FileSet
	variables []string
}

// WithRunInputs fixes the file set and the names of the run variables.
// The job never holds the values of the variables.
func (s *Spec) WithRunInputs(files *FileSet, names []string) (Spec, error) {
	out := *s
	out.inputs = nil
	if files == nil && len(names) == 0 {
		return out, nil
	}
	if files != nil {
		files = new(*files)
	}
	out.inputs = &runInputs{files: files, variables: slices.Clone(names)}
	if err := out.checkInputs(PhasePlan); err != nil {
		return Spec{}, err
	}
	return out, nil
}

// RunInputs returns a copy of the metadata of the run inputs.
func (s *Spec) RunInputs() (*FileSet, []string) {
	if s.inputs == nil {
		return nil, nil
	}
	files := s.inputs.files
	if files != nil {
		files = new(*files)
	}
	return files, slices.Clone(s.inputs.variables)
}

func (s *Spec) checkInputs(kind PhaseKind) error {
	if s.inputs == nil {
		return nil
	}
	var noLocation Location

	switch {
	case s.Executor != ExecutorRunner:
		return fmt.Errorf("%w: only a runner job takes run inputs", ErrInvalid)
	case s.inputs.files != nil && s.Location != noLocation:
		return fmt.Errorf("%w: a job cannot have both a code location and a file set", ErrInvalid)
	case kind != PhasePlan:
		return fmt.Errorf("%w: only a plan phase takes a file set or run variables", ErrInvalid)
	case len(s.inputs.variables) == 0:
		return nil
	}
	for i := range s.Steps {
		step := &s.Steps[i]
		if s.Unit.Tool() == "opentofu" && step.Phase == PhasePlan && step.Role == RoleTool &&
			PlanArgument(step.Args) > 0 {
			return nil
		}
	}
	return fmt.Errorf("%w: run variables need a step that runs tofu plan", ErrInvalid)
}

// AssignmentVersion returns the version a launcher needs for this phase.
// An assignment with profiles needs version 3 even without a time limit.
func (s *Spec) AssignmentVersion(kind PhaseKind) (int, error) {
	if err := s.checkInputs(kind); err != nil {
		return 0, err
	}
	if s.inputs != nil {
		return FileSetAssignmentVersion, nil
	}
	if len(s.Profiles) != 0 {
		return PhaseVersion, nil
	}
	execution := s.Execution()
	if s.Executor == ExecutorWriteBack || execution.Timeout(kind) != 0 {
		const timedAssignmentVersion = 2
		return timedAssignmentVersion, nil
	}
	return 1, nil
}

// AssignmentMatches reports whether the operation carries the fields of the
// phase. Older servers queued every phase at version 2 or 3. Keep those
// restrictions, but never claim inputs below their minimum version.
func AssignmentMatches(stored, required int) bool {
	return required >= 1 && stored >= required &&
		(stored <= PhaseVersion || stored == required && required == FileSetAssignmentVersion)
}
