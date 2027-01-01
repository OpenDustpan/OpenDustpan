package job

import (
	"fmt"

	"opendustpan.org/opendustpan/internal/stepoutput"
)

// ValidateRunnerSteps checks default steps in the context of their job.
// Settings and custom steps must pass ValidateSteps without this exception.
func (s *Spec) ValidateRunnerSteps() error {
	if err := s.CheckDisplay(); err != nil {
		return err
	}
	return validateSteps(s.Steps, true)
}

// CheckDisplay checks the output of a preview at job start and on a stored job.
func (s *Spec) CheckDisplay() error {
	outputs := 0
	display := false
	for i := range s.Steps {
		st := &s.Steps[i]
		// Defense in depth: direct store writes do not pass through the executor.
		if err := validateOutputs(st.Outputs, true); err != nil {
			return err
		}
		outputs += len(st.Outputs)
		if s.Unit.Tool() == stepoutput.Pulumi && st.unsafePulumi(s.Operation) {
			return fmt.Errorf("%w: the Pulumi step has an unsafe flag", ErrInvalid)
		}
		for _, o := range st.Outputs {
			if !o.FromStep() {
				continue
			}
			display = true
			if o.Kind != OutputPlanDisplay || !s.displayStep(st) {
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
	return s.Executor == ExecutorRunner && s.Operation == OperationPlan && s.Purpose == "" &&
		s.Unit.Tool() == stepoutput.Pulumi && e.StepsOrigin() == DefaultOrigin() &&
		st.previewStep() &&
		stepoutput.Preview(s.Unit.String(), s.Unit.Namespace().String(), st.Args)
}

func (st *Step) unsafePulumi(op Operation) bool {
	for _, o := range st.Outputs {
		if stepoutput.Unsafe(o.args) {
			return true
		}
	}
	return op == OperationPlan && (stepoutput.Unsafe(st.Args) ||
		(stepoutput.Structured(st.Args) && (len(st.Outputs) != 1 || !st.Outputs[0].FromStep())))
}

func (st *Step) previewStep() bool {
	return st.Name == "preview" && st.Role == RoleTool && st.Phase == PhasePlan &&
		!st.ChangesResources && !st.AllowFailure && st.Dir == ""
}
