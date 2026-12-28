package run

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// ErrToolFiles reports the files of a tool that the launcher could not make.
// The step does not start.
var ErrToolFiles = errors.New("the files of the tool could not be made")

// envDataHome names a second directory where OpenTofu looks for plugins.
const envDataHome = "XDG_DATA_HOME"

// envPulumiOtherFile names a directory whose credentials file the Pulumi
// CLI prefers over the one in PULUMI_HOME.
const envPulumiOtherFile = "PULUMI_CREDENTIALS_PATH"

// addToolFiles makes the files with which the tool of the job finds the server
// and its credentials, and adds their variables to files. sDir is the directory
// of the step, and stepVars holds the variables that the step sets. A tool that
// the launcher does not know and an empty token are refused: a tool with no
// credentials would use what it finds in the image.
func (r *phaseRun) addToolFiles(sDir, token string, stepVars, files map[string]string) error {
	delivery, err := launcher.DeliveryFor(launcher.Tool(r.sess.Assignment.Tool))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrToolFiles, err)
	}

	if token == "" {
		return fmt.Errorf("%w: %w: the server gave no job token", ErrToolFiles, launcher.ErrNoCredentials)
	}

	if delivery == launcher.DeliveryFile {
		return r.addPulumi(sDir, token, stepVars, files)
	}

	// OpenTofu also looks for a credentials helper in the directory that this
	// variable names, and an earlier step could leave a program there.
	if _, set := stepVars[envDataHome]; set {
		return fmt.Errorf("%w: a tool step of OpenTofu cannot set %s", ErrToolFiles, envDataHome)
	}

	path, err := r.identity.openTofuFiles(sDir, r.home)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrToolFiles, err)
	}

	return addToolVar(files, launcher.EnvOpenTofuConfig, path)
}

// addPulumi makes the Pulumi home directory of the step and adds the variables
// of the Pulumi CLI.
func (r *phaseRun) addPulumi(sDir, token string, stepVars, files map[string]string) error {
	if _, set := stepVars[envPulumiOtherFile]; set {
		return fmt.Errorf("%w: a tool step of Pulumi cannot set %s", ErrToolFiles, envPulumiOtherFile)
	}

	// The CLI compares the URL with the keys of the credentials file as text.
	server := strings.TrimRight(r.sess.Assignment.ServerURL, "/")

	path, err := r.identity.pulumiFiles(sDir, r.home, server, token)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrToolFiles, err)
	}

	for _, v := range [][2]string{
		{launcher.EnvPulumiHome, path},
		{launcher.EnvPulumiBackend, server},
		{launcher.EnvPulumiStore, launcher.PulumiStorePlaintext},
		{launcher.EnvPulumiHelper, launcher.PulumiHelperNone},
	} {
		err = addToolVar(files, v[0], v[1])
		if err != nil {
			return err
		}
	}

	return nil
}

// addToolVar adds one variable of the tool, and refuses a name that a
// credential file of the profile has already.
//
// Defense in depth: the allowlist of the credential file variables holds no
// variable of a tool; this check stays so that a longer allowlist cannot
// replace the configuration of the launcher.
func addToolVar(files map[string]string, name, value string) error {
	if _, dup := files[name]; dup {
		return fmt.Errorf("%w: the variable %s is set twice", ErrToolFiles, name)
	}

	files[name] = value

	return nil
}

// openTofuFiles writes the CLI configuration of OpenTofu in the directory of
// the step, links the launcher as the credentials helper in home, and returns
// the path of the configuration. Neither file holds a credential.
func (s stepIdentity) openTofuFiles(sDir, home string) (string, error) {
	if err := s.linkHelper(home); err != nil {
		return "", err
	}

	config := bytes.NewReader(launcher.OpenTofuConfig())
	if err := s.writeStepFile(sDir, stepDirItself, launcher.FileOpenTofuConfig, config); err != nil {
		return "", fmt.Errorf("write %s: %w", launcher.FileOpenTofuConfig, err)
	}

	return filepath.Join(sDir, launcher.FileOpenTofuConfig), nil
}

// pulumiFiles makes the Pulumi home directory of the step with the credentials
// file, links the plugin directory of home in it, and returns its path. The
// token goes to the child over its standard input, never in an argument.
func (s stepIdentity) pulumiFiles(sDir, home, server, token string) (string, error) {
	content, err := launcher.PulumiCredentials(server, token)
	if err != nil {
		return "", fmt.Errorf("make %s: %w", launcher.FilePulumiCredentials, err)
	}

	if err = s.mkdirStep(sDir, launcher.DirPulumiHome); err != nil {
		return "", fmt.Errorf("make %s: %w", launcher.DirPulumiHome, err)
	}

	err = s.linkPlugins(sDir, home)
	if err != nil {
		return "", err
	}

	dir, name := launcher.DirPulumiHome, launcher.FilePulumiCredentials
	if err = s.writeStepFile(sDir, dir, name, bytes.NewReader(content)); err != nil {
		return "", fmt.Errorf("write %s: %w", name, err)
	}

	// Defense in depth: the child that writes the file checks it too. The check
	// here stays so that a swap after the write cannot give the step a file of
	// another user.
	if err = s.checkStepFile(sDir, dir, name); err != nil {
		return "", fmt.Errorf("check %s: %w", name, err)
	}

	return filepath.Join(sDir, dir), nil
}

// linkPlugins links the plugin directory of home into the Pulumi home directory
// of the step.
func (s stepIdentity) linkPlugins(sDir, home string) error {
	if s.user != nil {
		return s.runChild([]string{"plugins", sDir, home}, nil, io.Discard)
	}

	if err := stepchild.LinkPluginCache(sDir, home); err != nil {
		return fmt.Errorf("link the Pulumi plugins: %w", err)
	}

	return nil
}

// linkHelper links the launcher as the credentials helper of OpenTofu in home.
// With a step user the child does it, because the launcher cannot open a
// directory of the step user.
func (s stepIdentity) linkHelper(home string) error {
	if s.user != nil {
		return s.runChild([]string{"link", home}, nil, io.Discard)
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find the launcher binary: %w", err)
	}

	if err = stepchild.LinkHelper(home, exe); err != nil {
		return fmt.Errorf("link the credentials helper: %w", err)
	}

	return nil
}
