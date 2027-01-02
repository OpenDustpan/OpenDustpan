package protocol

import (
	"encoding/json"
	"errors"

	"opendustpan.org/opendustpan/internal/stepoutput"
)

// ErrDisplay reports an invalid source or command for a readable preview.
var ErrDisplay = errors.New("the Pulumi preview output or its command is not valid")

// UnmarshalJSON refuses a second source even when its value is empty.
func (o *Output) UnmarshalJSON(data []byte) error {
	if stepoutput.CheckJSON(data) != nil {
		return ErrDisplay
	}
	type wire Output
	var value wire
	if err := json.Unmarshal(data, &value); err != nil {
		return ErrDisplay
	}
	*o = Output(value)
	return nil
}

// CheckDisplay checks the decoded assignment before any step starts.
func (a *Assignment) CheckDisplay() error {
	for i := range a.Steps {
		if err := a.CheckStepDisplay(&a.Steps[i]); err != nil {
			return err
		}
	}
	return nil
}

// CheckStepDisplay checks a step against its assignment at the point of use.
func (a *Assignment) CheckStepDisplay(s *Step) error {
	if a.Tool == stepoutput.Pulumi && (stepoutput.Unsafe(s.Args) ||
		(stepoutput.Structured(s.Args) && (len(s.Outputs) != 1 || !s.Outputs[0].StandardOutput))) {
		return ErrDisplay
	}
	for _, o := range s.Outputs {
		if a.Tool == stepoutput.Pulumi && stepoutput.Unsafe(o.Args) {
			return ErrDisplay
		}
		if !o.StandardOutput {
			continue
		}
		if !o.displayOnly() || !a.displayStep(s) {
			return ErrDisplay
		}
	}
	return nil
}

func (a *Assignment) displayStep(s *Step) bool {
	if a.Tool != stepoutput.Pulumi || a.Phase != "plan" || a.Sweep != "" || a.Plan != nil ||
		!s.previewStep() ||
		!stepoutput.Preview(a.Unit, a.Namespace, s.Args) {
		return false
	}
	outputs := 0
	for i := range a.Steps {
		outputs += len(a.Steps[i].Outputs)
	}
	return outputs == 1 && len(s.Outputs) == 1
}

func (s *Step) previewStep() bool {
	return s.Name == "preview" && s.Role == "tool" && s.Dir == "" && !s.AllowFailure && !s.ChangesResources &&
		!s.CountResources
}

func (o *Output) displayOnly() bool {
	return o.Kind == "plan-display" && o.Path == "" && o.Args == nil && !o.Needed
}
