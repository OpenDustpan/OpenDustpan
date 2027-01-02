package job

import (
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/internal/stepoutput"
)

// ValidateRunnerSteps checks default steps in the context of their job.
// Settings and custom steps must pass ValidateSteps without this exception.
func (s *Spec) ValidateRunnerSteps() error {
	if err := s.CheckDisplay(); err != nil {
		return err
	}
	return checkStepList(s.Steps)
}

// CheckDisplay checks the output of a preview at job start and on a stored job.
func (s *Spec) CheckDisplay() error {
	outputs := 0
	display := false
	for i := range s.Steps {
		st := &s.Steps[i]
		// Defense in depth: direct store writes do not pass through the executor.
		if err := validateOutputs(st.Outputs); err != nil {
			return err
		}
		outputs += len(st.Outputs)
		if s.Unit.Tool() == stepoutput.Pulumi && st.unsafePulumi(s.Operation) {
			return fmt.Errorf("%w: the Pulumi step has an unsafe flag", ErrInvalid)
		}
		if slices.ContainsFunc(st.Outputs, Output.FromStep) {
			display = true
			if !s.displayStep(st) {
				return fmt.Errorf("%w: only the Pulumi preview can supply the display from standard output", ErrInvalid)
			}
		}
	}
	if display && outputs != 1 {
		return fmt.Errorf("%w: the preview needs only the display", ErrInvalid)
	}
	return nil
}

func (s *Spec) displayStep(st *Step) bool {
	e := s.Execution()
	return len(st.Outputs) == 1 && st.Outputs[0].Kind == OutputPlanDisplay &&
		s.Executor == ExecutorRunner && s.Operation == OperationPlan && s.Purpose == "" &&
		s.Unit.Tool() == stepoutput.Pulumi &&
		e.StepsOrigin() == DefaultOrigin() &&
		st.previewStep() &&
		stepoutput.Preview(s.Unit.String(), s.Unit.Namespace().String(), st.Args)
}

func (s *Step) unsafePulumi(op Operation) bool {
	for _, o := range s.Outputs {
		if stepoutput.Unsafe(o.args) {
			return true
		}
	}
	return op == OperationPlan && (stepoutput.Unsafe(s.Args) ||
		(stepoutput.Structured(s.Args) && (len(s.Outputs) != 1 || !s.Outputs[0].FromStep())))
}

func (s *Step) previewStep() bool {
	return s.Name == "preview" && s.Role == RoleTool && s.Phase == PhasePlan &&
		!s.ChangesResources && !s.AllowFailure && s.Dir == ""
}
