package run

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// ErrProfileValues reports values of a profile that the launcher cannot give to
// the tool. The step does not start, and the error holds no value.
var ErrProfileValues = errors.New("the values of the profile are not valid")

// maxProfileVariables is the most variables that a step gets from its profiles.
const maxProfileVariables = 256

// maxProfileVariableBytes is the longest value of one variable.
const maxProfileVariableBytes = 32 << 10

// keepProfileMasks keeps the secrets of the profiles for the logs of the later steps
// of the phase.
func (r *phaseRun) keepProfileMasks(creds *protocol.CredentialsResponse) {
	keep := func(secret []byte) {
		if !slices.ContainsFunc(r.profileMasks, func(have []byte) bool { return bytes.Equal(have, secret) }) {
			r.profileMasks = append(r.profileMasks, bytes.Clone(secret))
		}
	}

	for i := range creds.Files {
		keep(creds.Files[i].Content)
	}

	for _, secret := range creds.Secrets {
		keep(secret)
	}
}

// movesToolFiles reports whether the variable name makes a tool read its files from
// another directory. addToolFiles refuses the same names in a step.
func movesToolFiles(name string) bool {
	return strings.EqualFold(name, envDataHome) || strings.EqualFold(name, envPulumiOtherFile)
}

// addProfile gives the step the variables and the values of its profiles. It adds
// the variables to vars, and the flag of the values file to cmd. The masks hold each
// secret already.
func (r *phaseRun) addProfile(
	step *protocol.Step,
	creds *protocol.CredentialsResponse,
	vars map[string]string,
	cmd *exec.Cmd,
	log launcher.Masker,
) error {
	for _, p := range r.sess.Assignment.Profiles {
		r.note(log, fmt.Sprintf("the step uses revision %d of profile %q", p.Revision, oneLine(p.Name)))
	}

	for _, name := range creds.Withheld {
		r.note(log, fmt.Sprintf("the step does not get %s of the profile: it needs a secret of the other phase",
			oneLine(name)))
	}

	if err := addProfileVariables(step, creds.Variables, vars); err != nil {
		return err
	}

	if len(creds.Values) == 0 {
		return nil
	}

	if !step.TakesValues {
		r.note(log, "the profile has values for OpenTofu, and this step does not take them")

		return nil
	}

	path, err := r.identity.writeProfileValues(r.stepDirPath, creds.Values)
	if err != nil {
		return err
	}

	// Defense in depth: the server marks the steps that take the file. This check
	// stays so that a mark on another command cannot add an argument to it.
	if !launcher.TakesValues(cmd.Args) {
		return fmt.Errorf("%w: the step is no command of OpenTofu that takes a values file", ErrProfileValues)
	}

	// After the program and its command. The flag comes first, so a flag of the step
	// wins over it.
	const first = 2

	cmd.Args = slices.Insert(slices.Clone(cmd.Args), first, "-var-file="+path)

	return nil
}

// addProfileVariables adds the variables of the profiles to vars.
//
// Defense in depth: the server checks each name and each value at the start of
// the job and at the open. The checks here stay so that no answer can set a
// variable that changes how a program starts, and they do not rely on the server.
func addProfileVariables(step *protocol.Step, in []protocol.CredentialVariable, vars map[string]string) error {
	if len(in) > maxProfileVariables {
		return fmt.Errorf("%w: %d variables, the limit is %d", ErrProfileValues, len(in), maxProfileVariables)
	}

	for _, v := range in {
		// Defense in depth: CheckRunVariable refuses the names too. This check stays
		// so that a shorter list there cannot move the credentials of the tool.
		if movesToolFiles(v.Name) {
			return fmt.Errorf("%w: %s moves the files of the tool", ErrProfileValues, v.Name)
		}

		if err := profile.CheckRunVariable(v.Name); err != nil {
			return fmt.Errorf("%w: %w", ErrProfileValues, err)
		}

		if len(v.Value) > maxProfileVariableBytes || strings.ContainsRune(v.Value, 0) {
			return fmt.Errorf("%w: the variable %s holds a NUL byte or more than %d bytes",
				ErrProfileValues, v.Name, maxProfileVariableBytes)
		}

		if _, set := step.Env[v.Name]; set {
			return fmt.Errorf(
				"%w: the profile and the step %s set the variable %s",
				ErrProfileValues,
				step.Name,
				v.Name,
			)
		}

		if _, set := vars[v.Name]; set {
			return fmt.Errorf("%w: the variable %s is set twice", ErrProfileValues, v.Name)
		}

		vars[v.Name] = v.Value
	}

	return nil
}

// writeProfileValues writes the values file in the directory of the step and
// returns its path. With a step user, a child writes it, and the content goes to
// the child over its standard input.
func (s stepIdentity) writeProfileValues(sDir string, values json.RawMessage) (string, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(values, &object); err != nil || object == nil {
		// The cause can hold a part of a value.
		return "", fmt.Errorf("%w: they are not one JSON object", ErrProfileValues)
	}

	name := launcher.FileProfileValues
	if err := s.writeStepFile(sDir, stepDirItself, name, bytes.NewReader(values)); err != nil {
		return "", fmt.Errorf("write %s: %w", name, err)
	}

	// Defense in depth: the child that writes the file checks it too. This check
	// stays so that a swap after the write cannot give the step another file.
	if err := s.checkStepFile(sDir, stepDirItself, name); err != nil {
		return "", fmt.Errorf("check %s: %w", name, err)
	}

	return filepath.Join(sDir, name), nil
}
