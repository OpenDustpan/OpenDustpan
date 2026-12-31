package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/job"
)

// stepInvalidCode is the code of a steps file that the command refuses.
const stepInvalidCode = "launcher.step-invalid"

// stepsValidateUsage is the usage line of the command.
const stepsValidateUsage = "usage: opendustpan job steps validate <file>"

// stepsShapeText says what shape the steps file must have.
const stepsShapeText = "the file must hold a JSON array of steps. " +
	"Each step is an object with a name and args. " +
	"Run opendustpan job steps validate --help for the usage"

// stepInvalidExit is the exit code of a refused steps file.
const stepInvalidExit = 2

const (
	// jsonEscapeBytes is the most bytes that JSON writes for one byte of a
	// string, as in "\u001f".
	jsonEscapeBytes = 6
	// stepFileOverhead is the most JSON text of one step around its name and
	// its arguments: the two keys, the brackets, the quotes, the commas and
	// a share of the whitespace.
	stepFileOverhead = 32
)

// stepsFileLimit is the largest steps file that the command reads. The
// arguments of all steps hold at most job.MaxArgsBytes bytes, and JSON writes
// one byte as up to six bytes. Each step adds its longest name, a quote and
// a comma for each argument, and the keys that hold them.
const stepsFileLimit = jsonEscapeBytes*job.MaxArgsBytes +
	job.MaxSteps*(job.MaxStepName+3*job.MaxArgs+stepFileOverhead)

// stepFile is one step of a validate file: its name and its arguments only.
type stepFile struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

// stepInvalidError reports a steps file that the command refuses.
type stepInvalidError struct {
	text string
}

// Error returns the code and the text of the refusal.
func (e *stepInvalidError) Error() string {
	return stepInvalidCode + ": " + e.text
}

// ExitCode returns the exit code of the refusal.
func (e *stepInvalidError) ExitCode() int {
	return stepInvalidExit
}

// jobStepsValidateCommand returns the command row of
// "opendustpan job steps validate".
func jobStepsValidateCommand(run cli.RunFunc) cli.Command {
	return cli.Command{
		Path:     []string{"job", "steps", "validate"},
		Synopsis: "Check a local steps file with the rules that the server applies.",
		Settings: nil,
		Run:      run,
	}
}

// jobStepsValidate checks a local steps file. It calls no server.
func jobStepsValidate(_ context.Context, args []string, stdout, _ io.Writer) error {
	path, err := stepsFileArg(args, stdout)
	if err != nil {
		return err
	}

	raw, err := readStepsFile(path)
	if err != nil {
		return err
	}

	steps, err := decodeSteps(raw)
	if err != nil {
		return err
	}

	checked := make([]job.Step, len(steps))
	for i := range steps {
		checked[i] = job.Step{
			Name: steps[i].Name, Role: job.RoleTool, Phase: job.PhaseApply, Args: steps[i].Args, Env: nil, Dir: "",
			Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		}
	}

	if refused := refuseSteps(checked); refused != nil {
		return refused
	}

	if _, err = fmt.Fprintf(stdout, "%d steps\n", len(checked)); err != nil {
		return fmt.Errorf("write the step count: %w", err)
	}

	return nil
}

// stepsFileArg returns the one file name in args. A flag set with no flags
// gives -h and --help the same meaning as in the other commands: it prints
// the usage and returns flag.ErrHelp, which run maps to exit code 0.
func stepsFileArg(args []string, stdout io.Writer) (string, error) {
	fs := flag.NewFlagSet("job steps validate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	if err := cli.Parse(fs, args); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			return "", &stepInvalidError{text: stepsValidateUsage}
		}

		if _, werr := fmt.Fprintln(stdout, stepsValidateUsage); werr != nil {
			return "", fmt.Errorf("write usage: %w", werr)
		}

		return "", fmt.Errorf("show usage: %w", err)
	}

	if fs.NArg() != 1 {
		return "", &stepInvalidError{text: stepsValidateUsage}
	}

	return fs.Arg(0), nil
}

// stepsReadText answers the text of a steps file that cannot be read. The person
// has the path in the command line, and the path can be a secret in the wrong
// place, so the text shows of err only the error of the operating system.
func stepsReadText(err error) string {
	const text = "the steps file cannot be read: set the path of a file that the program can read"

	if number, ok := errors.AsType[syscall.Errno](err); ok {
		return text + " (" + number.Error() + ")"
	}

	return text
}

// jsonOffset answers the place of a JSON syntax error, or no text.
func jsonOffset(err error) string {
	if syntax, ok := errors.AsType[*json.SyntaxError](err); ok {
		return fmt.Sprintf(" at byte %d", syntax.Offset)
	}

	return ""
}

// decodeSteps decodes the steps file. It refuses a value that is not a JSON
// array of step objects, and it never shows a Go type to the user.
func decodeSteps(raw []byte) ([]stepFile, error) {
	// Defense in depth: the decoder below also refuses a value that is not an
	// array, but it accepts null as an empty array. This check refuses null,
	// an object, a string and a number with the same message.
	if first := bytes.TrimSpace(raw); len(first) == 0 || first[0] != '[' {
		return nil, &stepInvalidError{text: "parse the steps file: " + stepsShapeText}
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var steps []stepFile
	if err := dec.Decode(&steps); err != nil {
		if _, isType := errors.AsType[*json.UnmarshalTypeError](err); isType {
			// The text of a type error names a Go type. Do not show it.
			return nil, &stepInvalidError{text: "parse the steps file: " + stepsShapeText}
		}

		// The text of any other error can hold a part of the file.
		return nil, &stepInvalidError{text: "parse the steps file" + jsonOffset(err) + ": " + stepsShapeText}
	}

	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, &stepInvalidError{text: "parse the steps file: the file holds more than one value"}
	}

	return steps, nil
}

// readStepsFile reads the steps file at path. It reads at most
// stepsFileLimit+1 bytes and refuses a file that holds more than
// stepsFileLimit bytes, so that the command never holds a hostile file of
// any size in memory.
func readStepsFile(path string) ([]byte, error) {
	// The operator names the file, and the command only reads it. An os root
	// on the directory holds the name inside it, so a name that leads out of
	// the directory fails closed.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, &stepInvalidError{text: stepsReadText(err)}
	}

	file, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, &stepInvalidError{text: stepsReadText(errors.Join(err, root.Close()))}
	}

	// Defense in depth: the length check below is the refusal that a test
	// proves; this reader stays so that a file of any size holds at most
	// stepsFileLimit+1 bytes in memory, also when it grows during the read.
	raw, err := io.ReadAll(io.LimitReader(file, stepsFileLimit+1))
	closeErr := errors.Join(file.Close(), root.Close())

	if err != nil {
		return nil, &stepInvalidError{text: stepsReadText(err)}
	}

	if closeErr != nil {
		return nil, &stepInvalidError{text: stepsReadText(closeErr)}
	}

	if len(raw) > stepsFileLimit {
		return nil, &stepInvalidError{
			text: fmt.Sprintf("read the steps file: the file holds more than %d bytes", stepsFileLimit),
		}
	}

	return raw, nil
}

// refuseSteps returns one machine-readable error for each bad step. A rule
// across steps has no single step, so it comes first and alone, as the
// step-list check of the job package gives it: the command prints the same
// text as the server for a duplicate name and a bad argument in the same
// file. A bad name is a per-step refusal, and the loop gives one error for
// each bad step.
func refuseSteps(steps []job.Step) error {
	setErr := job.ValidateStepSet(steps)
	if setErr != nil && !badNameFirst(steps) {
		return &stepInvalidError{text: setErr.Error()}
	}

	var refused []error

	for i := range steps {
		if err := job.ValidateStepName(steps[i].Name); err != nil {
			refused = append(refused, &stepInvalidError{
				text: fmt.Sprintf("step %d %q: %v", i, steps[i].Name, err),
			})

			continue
		}

		if err := job.ValidateStepArgs(steps[i].Args); err != nil {
			refused = append(refused, &stepInvalidError{
				text: fmt.Sprintf("step %d %q: %v", i, steps[i].Name, err),
			})
		}
	}

	if len(refused) == 0 {
		return nil
	}

	return errors.Join(refused...)
}

// badNameFirst reports whether the first failure of ValidateStepSet belongs
// to one step. The count takes precedence over all names, and a duplicate
// takes precedence over a later malformed name. Total bytes come last.
func badNameFirst(steps []job.Step) bool {
	if len(steps) > job.MaxSteps {
		return false
	}

	seen := make(map[string]bool, len(steps))
	for i := range steps {
		name := steps[i].Name
		if job.ValidateStepName(name) != nil {
			return true
		}
		if seen[name] {
			return false
		}
		seen[name] = true
	}

	return false
}
