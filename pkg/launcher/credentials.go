package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/runner"
)

// Limits of the credential files and of the helper socket. Each limit is
// checked at its boundary, and each has a test at the limit and one over it.
const (
	// MaxCredentialFiles is the most files that a step gets.
	MaxCredentialFiles = 64
	// MaxCredentialFileBytes is the largest content of one credential file.
	MaxCredentialFileBytes = 64 << 10
	// MaxCredentialBytes is the largest total content of the files of a step.
	MaxCredentialBytes = 1 << 20
	// MaxHelperRequest is the longest request line of the helper socket. It
	// has room for the longest host and the longest path of a git request.
	MaxHelperRequest = 2 << 10
	// HelperReadTimeout is the longest wait for a full request line.
	HelperReadTimeout = 5 * time.Second
	// MaxHelperConns is the most connections that the helper socket holds open.
	MaxHelperConns = 16
)

// Errors of the credential files and of the helper socket.
var (
	// ErrCredentialFile reports a credential file whose name or content is
	// not valid.
	ErrCredentialFile = errors.New("credential file is not valid")
	// ErrCredentialVar reports a variable that is not a credential file
	// variable.
	ErrCredentialVar = errors.New("credential variable is not valid")
	// ErrHelperPeer reports a peer of the helper socket that is not the step
	// user.
	ErrHelperPeer = errors.New("helper peer is not the step user")
	// ErrHelperRequest reports a helper request that failed a boundary check.
	ErrHelperRequest = errors.New("helper request is not valid")
	// ErrPeerCred reports that the kernel gave no peer credentials.
	ErrPeerCred = errors.New("peer credentials are not available")
)

// ErrNoCredentials reports a helper request for a host that the launcher
// has no credential for, or a request outside a tool step.
var ErrNoCredentials = errors.New("no credential for this host")

// ErrUnsafeHelper reports a git credential helper that holds a character
// that runner.HelperRune does not allow. Such a value could add a line to
// the git configuration, or git could read it as another value.
var ErrUnsafeHelper = errors.New("git credential helper holds a character that is not allowed")

// ErrUnsafeGitHost reports a host of a git credential that is empty or holds
// a character that a host does not have. Such a value could add a line to the
// git configuration.
var ErrUnsafeGitHost = errors.New("host of the git credential is empty or holds a character that is not allowed")

// Files of the credentials on the memory-backed volume. The launcher writes
// each with mode 0600 before a step of the role tool, and deletes the
// directory of the step when the step ends. A step of the role hook gets
// none of them.
const (
	// FileOpenTofuConfig is the OpenTofu CLI configuration that names the
	// credentials helper. It holds no credential.
	FileOpenTofuConfig = "tofu.tfrc"
	// FileRunVariables holds the run variables of a plan step. It is in the
	// directory of the step.
	FileRunVariables = "run.tfvars"
	// DirPulumiHome is the Pulumi home directory of the step. It holds
	// FilePulumiCredentials.
	DirPulumiHome = "pulumi-home"
	// FilePulumiCredentials is the credentials file of the Pulumi CLI,
	// with the job token for the server.
	FilePulumiCredentials = "credentials.json"
	// FileGitConfig is the git configuration that names the git credential
	// helper. It holds no credential.
	FileGitConfig = "gitconfig"
	// FileProfileValues holds the values of the profiles for the variables of
	// OpenTofu, as one JSON object.
	FileProfileValues = "profile.tfvars.json"
	// DirProfile holds the credential files of the profile.
	DirProfile = "profile"
	// SocketHelper is the Unix socket on which the launcher answers its
	// helpers during a tool step. The socket has ModeSocket, and it and its
	// directory belong to the owner of the step (StepUser.Owner), so only
	// the user of the step reaches it. The launcher also checks that the
	// user ID of the peer of each connection is that owner.
	SocketHelper = "helper.sock"
)

// Tool is the lowercase code of a tool, as in a unit reference.
type Tool string

// The tools whose credentials the launcher gives.
const (
	ToolOpenTofu Tool = "opentofu"
	ToolPulumi   Tool = "pulumi"
)

// Delivery is how the job token reaches a tool.
type Delivery string

// The deliveries of the job token.
const (
	// DeliveryHelper: the launcher is the credentials helper of the tool.
	// The token stays in the memory of the launcher.
	DeliveryHelper Delivery = "helper"
	// DeliveryFile: the token is in a file of mode 0600 on the
	// memory-backed volume, for the time of the step.
	DeliveryFile Delivery = "file"
)

// DeliveryFor returns how the job token reaches tool t. It returns
// ErrNoCredentials for a tool that this package does not know: its steps
// get no job token.
func DeliveryFor(t Tool) (Delivery, error) {
	switch t {
	case ToolOpenTofu:
		return DeliveryHelper, nil
	case ToolPulumi:
		return DeliveryFile, nil
	default:
		return "", fmt.Errorf("%w: tool %q", ErrNoCredentials, t)
	}
}

// TakesValues reports whether args is a command of OpenTofu that reads a values
// file: tofu, then plan, refresh, apply or destroy.
func TakesValues(args []string) bool {
	return len(args) > 1 && args[0] == tofuProgram &&
		slices.Contains([]string{"plan", "refresh", "apply", "destroy"}, args[1])
}

// tofuProgram is the program of OpenTofu.
const tofuProgram = "tofu"

// OpenTofuConfig returns the OpenTofu CLI configuration of a tool step: it
// names the launcher as the credentials helper "dustpan", and nothing
// else. OpenTofu looks for the helper program HelperOpenTofu in its plugin
// directories, so the launcher links itself there, in the home directory
// of the step.
func OpenTofuConfig() []byte {
	return fmt.Appendf(nil, "credentials_helper %q {}\n", strings.TrimPrefix(HelperOpenTofu, "terraform-credentials-"))
}

// OpenTofuAnswer returns the answer of the credentials helper to the
// request "get host": {"token": token} for the host of the server, and {}
// for every other host, as the helper protocol of OpenTofu wants for a
// host with no credential. serverURL is the URL of the server.
func OpenTofuAnswer(host, serverURL, token string) ([]byte, error) {
	u, err := url.Parse(serverURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: the server URL has no host", ErrUsage)
	}

	if !strings.EqualFold(host, u.Host) || token == "" {
		return []byte("{}\n"), nil
	}

	b, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		return nil, fmt.Errorf("encode the answer of the helper: %w", err)
	}

	return append(b, '\n'), nil
}

// PulumiCredentials returns the content of the credentials file of the
// Pulumi CLI for a step: the server URL as the current backend, with the
// job token. The key accounts is for the releases that read it, for example
// 3.282.0, and the key accessTokens is for the older ones, for example 3.200.0.
func PulumiCredentials(serverURL, token string) ([]byte, error) {
	b, err := json.Marshal(map[string]any{
		"current":      serverURL,
		"accessTokens": map[string]string{serverURL: token},
		"accounts":     map[string]any{serverURL: map[string]string{"accessToken": token}},
	})
	if err != nil {
		return nil, fmt.Errorf("encode the Pulumi credentials file: %w", err)
	}

	return b, nil
}

// GitConfig returns the git configuration of a step: the credential helper
// helper, which is an absolute path or a bare git-credential- name. Git
// then starts it with no shell. With an empty helper, the configuration
// sets an empty helper list, so a step gets no credential from git
// configuration of the image. It returns ErrUnsafeHelper, and no
// configuration, for a helper that holds a character that
// runner.HelperRune does not allow.
func GitConfig(helper string) ([]byte, error) {
	// Defense in depth: runner.GitCredentials.Validate refuses such a
	// character when a pool is saved; this check stays so that a caller that
	// skips it, or a pool row from another version, cannot add a line to the
	// git configuration or change how git reads the value.
	if strings.ContainsFunc(helper, func(r rune) bool { return !runner.HelperRune(r) }) {
		return nil, fmt.Errorf("write git configuration: %w", ErrUnsafeHelper)
	}

	if helper == "" {
		return []byte("[credential]\n\thelper =\n"), nil
	}

	name := helper
	if !path.IsAbs(helper) {
		name = strings.TrimPrefix(helper, "git-credential-")
	}

	return fmt.Appendf(nil, "[credential]\n\thelper =\n\thelper = %s\n", name), nil
}

// ForgeGitConfig returns the git configuration of a step in the git
// credential mode forge: the configuration of GitConfig for HelperGit, and
// credential.useHttpPath for host, the host of the git credential with its
// port. With that setting git sends the path of the repository to the helper.
// The launcher gives no credential to a request with no path. The setting is
// for host only, so git sends no path for another host. It returns
// ErrUnsafeGitHost, and no configuration, for a host that is empty or holds a
// character that a host does not have.
func ForgeGitConfig(host string) ([]byte, error) {
	// Defense in depth: the launcher drops a credential whose host is not a
	// host name; this check stays so that a caller that skips it cannot add a
	// line or a section to the git configuration.
	if host == "" || strings.ContainsFunc(host, func(r rune) bool { return !gitHostRune(r) }) {
		return nil, fmt.Errorf("write git configuration: %w", ErrUnsafeGitHost)
	}

	b, err := GitConfig(HelperGit)
	if err != nil {
		return nil, err
	}

	return fmt.Appendf(b, "[credential \"https://%s\"]\n\tuseHttpPath = true\n", host), nil
}

// gitHostRune reports whether r is a character of a host name or an IP
// address, with an optional port.
func gitHostRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		strings.ContainsRune(".-:[]", r)
}

// TokenSource is the port through which a helper process asks the
// launcher for a credential during a tool step. The launcher answers on
// SocketHelper, and only while the step of the role tool runs.
type TokenSource interface {
	// Token returns the job token for the host of the server. It returns
	// ErrNoCredentials for any other host, and outside a tool step.
	Token(ctx context.Context, host string) (string, error)
	// GitToken returns a short-lived read-only token of the forge
	// connection of the job, for the git credential helper of the mode
	// forge. repositoryPath is the path of the git request. It returns
	// ErrNoCredentials for a host that is not the host of the repository of
	// the job, for a path that does not name that repository, and for every
	// request in the mode none or custom.
	GitToken(ctx context.Context, host, repositoryPath string) (string, error)
}

// Masker hides the secret values of a phase in the log of each step. The
// launcher gives it every value that it got through the credentials of the
// session. A value that a chunk boundary splits is still hidden.
type Masker interface {
	// Add adds a secret value. Values shorter than 4 bytes are not masked,
	// because they would hide common text. It returns an error when the
	// masker cannot hold the value; the step then fails before it starts.
	Add(value []byte) error
	// Mask masks p and sends it to the log, holding back the end of p
	// that could start a secret value.
	Mask(p []byte) error
	// Close sends what Mask held back.
	Close() error
}

// MemoryVolume is the port that prepares the credentials directory before
// the first step. On Linux, the adapter reads the type of the file system
// with statfs.
type MemoryVolume interface {
	// Prepare checks that dir is on tmpfs or ramfs, and then creates in it
	// a new directory with mode 0700 that the user of the launcher owns,
	// and returns its path. The launcher creates the directory of each
	// step in it, with the owner of StepUser.Owner. The volume itself can have another owner and
	// mode, for example an emptyDir of Kubernetes with the medium Memory.
	// It returns an error when dir is not on tmpfs or ramfs, or when the
	// new directory does not have the mode 0700 and the user of the
	// launcher as its owner after its creation. The launcher then ends with
	// ExitSandbox.
	Prepare(dir string) (string, error)
}

// The modes of what the launcher creates for a step.
const (
	// ModeDir is the mode of the directory of a step, of its
	// subdirectories and of the checkout directories.
	ModeDir = 0o700
	// ModeFile is the mode of a credential file of a step.
	ModeFile = 0o600
	// ModeSocket is the mode of SocketHelper.
	ModeSocket = 0o600
)

// StepUser is the user and the group of the processes of the steps, when
// the place lets the launcher run them as a user other than its own. The
// fields have one definition, runner.StepUser.
type StepUser runner.StepUser

// Owner is the user and the group that own a file.
type Owner struct {
	UID uint32
	GID uint32
}

// Owner returns the owner of the directory of each step, of its credential
// files, of SocketHelper and of the checkout: the step user and its group.
// There is no fallback to the launcher user. A step user that is the launcher
// user is refused at the start of the launcher, not mapped. The step reads its
// files with ModeDir and ModeFile, and other steps and processes of other users
// read nothing. The launcher keeps its own files (the session key stays in
// memory) out of them.
func (u StepUser) Owner() Owner {
	return Owner(u)
}
