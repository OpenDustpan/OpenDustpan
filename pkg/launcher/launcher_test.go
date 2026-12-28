package launcher_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
)

const server = "https://dustpan.example.com"

func TestParse(t *testing.T) {
	t.Parallel()

	k8s := []string{
		"/dustpan/bin/dustpan-launcher", "run", "--server", server, "--handoff", "kubernetes",
		"--coordinator", "https://coordinator.runners.svc:8443", "--ca-file", "/dustpan/ca.pem",
		"--token-file", "/var/run/secrets/opendustpan/token",
	}

	cases := []struct {
		name string
		argv []string
		mode launcher.Mode
		ok   bool
	}{
		{"kubernetes", k8s, launcher.ModeRun, true},
		{
			"stdin",
			[]string{"dustpan-launcher", "run", "--server", server, "--handoff", "stdin"},
			launcher.ModeRun,
			true,
		},
		{
			"vsock",
			[]string{"dustpan-launcher", "run", "--server", server, "--handoff", "vsock"},
			launcher.ModeRun,
			true,
		},
		{
			"pipe with dirs",
			[]string{
				"dustpan-launcher",
				"run",
				"--server",
				server,
				"--handoff",
				"pipe",
				"--work-dir",
				"/w",
				"--secrets-dir",
				"/s",
			},
			launcher.ModeRun,
			true,
		},
		{"copy", []string{"dustpan-launcher", "copy", "--dest", "/dustpan/bin"}, launcher.ModeCopy, true},
		{"opentofu helper", []string{
			"/home/step/.terraform.d/plugins/terraform-credentials-dustpan", "get",
			"dustpan.example.com",
		}, launcher.ModeOpenTofuHelper, true},
		{"git helper", []string{"/dustpan/secrets/bin/git-credential-dustpan", "get"}, launcher.ModeGitHelper, true},
		{"no argv", nil, "", false},
		{"no mode", []string{"dustpan-launcher"}, "", false},
		{"unknown mode", []string{"dustpan-launcher", "sh", "-c", "true"}, "", false},
		{"helper mode by name", []string{"dustpan-launcher", "git-helper"}, "", false},
		{"http server", []string{
			"dustpan-launcher", "run", "--server", "http://dustpan.example.com", "--handoff",
			"stdin",
		}, "", false},
		{"server with user", []string{
			"dustpan-launcher", "run", "--server", fakecred.URL("https", "u", "p", "dustpan.example.com", ""),
			"--handoff", "stdin",
		}, "", false},
		{"unknown handoff", []string{"dustpan-launcher", "run", "--server", server, "--handoff", "env"}, "", false},
		{"kubernetes without token file", k8s[:len(k8s)-2], "", false},
		{"stdin with coordinator", []string{
			"dustpan-launcher", "run", "--server", server, "--handoff", "stdin",
			"--coordinator", "https://c",
		}, "", false},
		{"unknown flag", []string{
			"dustpan-launcher", "run", "--server", server, "--handoff", "stdin", "--token",
			"x",
		}, "", false},
		{"flag twice", []string{
			"dustpan-launcher", "run", "--server", server, "--server", server, "--handoff",
			"stdin",
		}, "", false},
		{"flag with no value", []string{"dustpan-launcher", "run", "--server"}, "", false},
		{"dest for run", []string{
			"dustpan-launcher", "run", "--server", server, "--handoff", "stdin", "--dest",
			"/x",
		}, "", false},
		{"relative dest", []string{"dustpan-launcher", "copy", "--dest", "bin"}, "", false},
	}

	for _, tc := range cases {
		got, err := launcher.Parse(tc.argv)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, launcher.ErrUsage)) || got.Mode != tc.mode {
			t.Errorf("%s: Parse = %+v, %v, want mode %q ok %v", tc.name, got, err, tc.mode, tc.ok)
		}
	}
}

func TestParseDefaultsAndHelperArgs(t *testing.T) {
	t.Parallel()

	a, err := launcher.Parse([]string{"dustpan-launcher", "run", "--server", server, "--handoff", "pipe"})
	if err != nil || a.WorkDir != launcher.DefaultWorkDir || a.SecretsDir != launcher.DefaultSecretsDir {
		t.Fatalf("Parse = %+v, %v, want the default directories", a, err)
	}

	h, err := launcher.Parse([]string{launcher.HelperOpenTofu, "get", "dustpan.example.com"})
	if err != nil || !slices.Equal(h.HelperArgs, []string{"get", "dustpan.example.com"}) {
		t.Fatalf("Parse of the helper = %+v, %v", h, err)
	}
}

func TestCommandParsesBack(t *testing.T) {
	t.Parallel()

	cases := []launcher.Args{
		{ //nolint:gosec // The token file is a path, not a credential.
			Mode:        launcher.ModeRun,
			Server:      server,
			Handoff:     runner.HandoffKubernetes,
			Coordinator: "https://coordinator:8443",
			CAFile:      "/dustpan/ca.pem",
			TokenFile:   "/var/run/token",
			WorkDir:     launcher.DefaultWorkDir,
			SecretsDir:  launcher.DefaultSecretsDir,
			Dest:        "",
			HelperArgs:  nil,
			StepUser:    nil,
			AllowTLS12:  false, TLS12Destinations: nil,
		},
		{
			Mode: launcher.ModeRun, Server: server, Handoff: runner.HandoffStdin, Coordinator: "", CAFile: "",
			TokenFile: "", WorkDir: "/work", SecretsDir: "/secrets", Dest: "", HelperArgs: nil, StepUser: nil,
			AllowTLS12: false, TLS12Destinations: nil,
		},
	}

	for _, want := range cases {
		argv := launcher.Command(launcher.DefaultBinDir, &want)
		if argv[0] != "/dustpan/bin/dustpan-launcher" {
			t.Errorf("program = %q", argv[0])
		}

		got, err := launcher.Parse(argv)
		if err != nil {
			t.Fatalf("Parse(Command) = %v for %q", err, argv)
		}

		if got.Server != want.Server || got.Handoff != want.Handoff || got.Coordinator != want.Coordinator ||
			got.CAFile != want.CAFile || got.TokenFile != want.TokenFile || got.WorkDir != want.WorkDir ||
			got.SecretsDir != want.SecretsDir {
			t.Errorf("Parse(Command) = %+v, want %+v", got, want)
		}
	}
}

func TestDispositionFor(t *testing.T) {
	t.Parallel()

	cases := []struct {
		code launcher.ExitCode
		want launcher.Disposition
	}{
		{launcher.ExitOK, launcher.DispositionNone},
		{launcher.ExitClaimLost, launcher.DispositionNone},
		{launcher.ExitUsage, launcher.DispositionRelease},
		{launcher.ExitHandoff, launcher.DispositionRelease},
		{launcher.ExitVersion, launcher.DispositionRelease},
		{launcher.ExitSandbox, launcher.DispositionRelease},
		{launcher.ExitSource, launcher.DispositionExpire},
		{launcher.ExitUnreported, launcher.DispositionExpire},
		{launcher.ExitInternal, launcher.DispositionExpire},
		{1, launcher.DispositionExpire},
		{137, launcher.DispositionExpire},
		{-1, launcher.DispositionExpire},
	}

	for _, tc := range cases {
		if got := launcher.DispositionFor(tc.code); got != tc.want {
			t.Errorf("DispositionFor(%d) = %s, want %s", tc.code, got, tc.want)
		}
	}

	for _, c := range []launcher.ExitCode{
		launcher.ExitUsage, launcher.ExitHandoff, launcher.ExitVersion, launcher.ExitSandbox, launcher.ExitSource,
		launcher.ExitClaimLost, launcher.ExitUnreported, launcher.ExitInternal,
	} {
		if c < 1 || c > 125 {
			t.Errorf("exit code %d clashes with the codes of a shell or a signal", c)
		}
	}
}

// envInput returns an input with no step and no tool variable.
func envInput() launcher.EnvInput {
	return launcher.EnvInput{
		Path: "/usr/local/bin:/usr/bin", Home: "/dustpan/work/home", Tmp: "/dustpan/work/tmp",
		Dustpan: map[string]string{launcher.EnvJob: "job-1", launcher.EnvStep: "plan"}, Step: nil, Tool: nil,
	}
}

func TestBuildEnv(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		change func(in *launcher.EnvInput)
		want   []string
		ok     bool
	}{
		{"base", func(*launcher.EnvInput) {}, []string{
			"DUSTPAN_JOB_ID=job-1", "DUSTPAN_STEP=plan", "HOME=/dustpan/work/home", "LANG=C.UTF-8",
			"PATH=/usr/local/bin:/usr/bin", "TMPDIR=/dustpan/work/tmp",
		}, true},
		{"step and tool variables", func(in *launcher.EnvInput) {
			in.Step = map[string]string{"TF_IN_AUTOMATION": "1"}
			in.Tool = map[string]string{launcher.EnvOpenTofuConfig: "/dustpan/secrets/plan/tofu.tfrc"}
		}, []string{
			"DUSTPAN_JOB_ID=job-1", "DUSTPAN_STEP=plan", "HOME=/dustpan/work/home", "LANG=C.UTF-8",
			"PATH=/usr/local/bin:/usr/bin", "TF_CLI_CONFIG_FILE=/dustpan/secrets/plan/tofu.tfrc", "TF_IN_AUTOMATION=1",
			"TMPDIR=/dustpan/work/tmp",
		}, true},
		{"step sets PATH", func(in *launcher.EnvInput) { in.Step = map[string]string{"PATH": "/tmp"} }, nil, false},
		{
			"step sets home in lower case",
			func(in *launcher.EnvInput) { in.Step = map[string]string{"home": "/"} },
			nil,
			false,
		},
		{"step uses the reserved prefix", func(in *launcher.EnvInput) {
			in.Step = map[string]string{"dustpan_job_id": "x"}
		}, nil, false},
		{"step sets a credential", func(in *launcher.EnvInput) {
			in.Step = map[string]string{"AWS_SECRET_ACCESS_KEY": "x"}
		}, nil, false},
		{"step sets a tool variable", func(in *launcher.EnvInput) {
			in.Step = map[string]string{"PULUMI_HOME": "/tmp"}
			in.Tool = map[string]string{launcher.EnvPulumiHome: "/dustpan/secrets/apply/pulumi-home"}
		}, nil, false},
		{"launcher variable without the prefix", func(in *launcher.EnvInput) {
			in.Dustpan = map[string]string{"JOB": "x"}
		}, nil, false},
		{
			"tool variable sets HOME",
			func(in *launcher.EnvInput) { in.Tool = map[string]string{"HOME": "/"} },
			nil,
			false,
		},
	}

	for _, tc := range cases {
		in := envInput()
		tc.change(&in)

		got, err := launcher.BuildEnv(in)
		if tc.ok != (err == nil) || (err != nil && !errors.Is(err, launcher.ErrEnv)) {
			t.Errorf("%s: BuildEnv = %v, want ok %v", tc.name, err, tc.ok)

			continue
		}

		if tc.ok && !slices.Equal(got, tc.want) {
			t.Errorf("%s: BuildEnv = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestCredentialDelivery(t *testing.T) {
	t.Parallel()

	if d, err := launcher.DeliveryFor(launcher.ToolOpenTofu); err != nil || d != launcher.DeliveryHelper {
		t.Errorf("DeliveryFor(opentofu) = %s, %v", d, err)
	}

	if d, err := launcher.DeliveryFor(launcher.ToolPulumi); err != nil || d != launcher.DeliveryFile {
		t.Errorf("DeliveryFor(pulumi) = %s, %v", d, err)
	}

	if _, err := launcher.DeliveryFor("terraform"); !errors.Is(err, launcher.ErrNoCredentials) {
		t.Errorf("DeliveryFor(terraform) = %v, want ErrNoCredentials", err)
	}

	if got := string(launcher.OpenTofuConfig()); got != "credentials_helper \"dustpan\" {}\n" {
		t.Errorf("OpenTofuConfig = %q", got)
	}
}

func TestOpenTofuAnswer(t *testing.T) {
	t.Parallel()

	cases := []struct {
		host, token, want string
	}{
		{"dustpan.example.com", "tok", `{"token":"tok"}` + "\n"},
		{"DUSTPAN.example.com", "tok", `{"token":"tok"}` + "\n"},
		{"registry.opentofu.org", "tok", "{}\n"},
		{"dustpan.example.com", "", "{}\n"},
	}

	for _, tc := range cases {
		got, err := launcher.OpenTofuAnswer(tc.host, server, tc.token)
		if err != nil || string(got) != tc.want {
			t.Errorf("OpenTofuAnswer(%s) = %q, %v, want %q", tc.host, got, err, tc.want)
		}
	}

	if _, err := launcher.OpenTofuAnswer("x", "not a url", "tok"); err == nil {
		t.Error("OpenTofuAnswer with a bad server URL succeeded")
	}

	const secret = "not-a-real-word"

	_, err := launcher.OpenTofuAnswer("x", fakecred.URL("https", "user", secret, "server.example:port", ""), "tok")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Error("OpenTofuAnswer accepted a bad server URL with a password, or its error holds the password")
	}
}

func TestPulumiCredentials(t *testing.T) {
	t.Parallel()

	b, err := launcher.PulumiCredentials(server, "tok")
	if err != nil {
		t.Fatalf("PulumiCredentials: %v", err)
	}

	var got struct {
		Current      string            `json:"current"`
		AccessTokens map[string]string `json:"accessTokens"`
		Accounts     map[string]struct {
			AccessToken string `json:"accessToken"`
		} `json:"accounts"`
	}

	// Some releases of the CLI read accounts, and older ones read accessTokens.
	if err := json.Unmarshal(b, &got); err != nil || got.Current != server || got.AccessTokens[server] != "tok" ||
		got.Accounts[server].AccessToken != "tok" {
		t.Fatalf("PulumiCredentials = %s, %v", b, err)
	}
}

func TestGitConfig(t *testing.T) {
	t.Parallel()

	cases := []struct{ helper, want string }{
		{"", "[credential]\n\thelper =\n"},
		{launcher.HelperGit, "[credential]\n\thelper =\n\thelper = dustpan\n"},
		{"/usr/local/bin/vault-helper", "[credential]\n\thelper =\n\thelper = /usr/local/bin/vault-helper\n"},
	}

	for _, tc := range cases {
		b, err := launcher.GitConfig(tc.helper)
		if err != nil {
			t.Fatalf("GitConfig(%q) error = %v", tc.helper, err)
		}

		got := string(b)
		if got != tc.want || strings.Contains(got, "!") {
			t.Errorf("GitConfig(%q) = %q, want %q", tc.helper, got, tc.want)
		}
	}
}

// TestForgeGitConfig proves the git configuration of the mode forge: only the
// helper of the launcher, and the path of a request for the one host. A host
// that could add a line or a section gives no configuration.
//
// Removal test: remove the check of the host, and each hostile host gives a
// configuration.
func TestForgeGitConfig(t *testing.T) {
	t.Parallel()

	for _, host := range []string{"github.com", "git.example.test:8443", "[2001:db8::1]:443"} {
		got, err := launcher.ForgeGitConfig(host)
		want := "[credential]\n\thelper =\n\thelper = dustpan\n[credential \"https://" + host + "\"]\n\tuseHttpPath = true\n"

		if err != nil || string(got) != want {
			t.Errorf("ForgeGitConfig(%q) = %q, %v, want %q", host, got, err, want)
		}
	}

	for _, host := range []string{
		"", "a\"]\n[core]\n\tsshCommand = evil", "a\nb", "a\rb", "a\x00b", `a\b`, `a"b`, "a b", "a/b", "ada@a", "a*",
		"g\u0456t.example.test",
	} {
		got, err := launcher.ForgeGitConfig(host)
		if !errors.Is(err, launcher.ErrUnsafeGitHost) || got != nil {
			t.Errorf("ForgeGitConfig(%q) = %q, %v, want no configuration and ErrUnsafeGitHost", host, got, err)
		}
	}
}

// TestGitConfigRefusesUnsafeCharacters sends each hostile helper straight to
// GitConfig, as if the validation of the pool had not run: a control
// character, and a character that git reads as syntax in a value.
func TestGitConfigRefusesUnsafeCharacters(t *testing.T) {
	t.Parallel()

	for _, helper := range []string{
		"git-credential-x\n[core]\nsshCommand=evil",
		"/usr/bin/a\nhelper = /tmp/evil",
		"/usr/bin/helper\r",
		"\n",
		"git-credential-x\x00",
		"git-credential-x\x7f",
		"/usr/bin/a\x1bb",
		`/usr/bin/x"y`,
		`/usr/bin/x\y`,
		"/usr/bin/x#y",
		"/usr/bin/x;y",
		"!sh -c evil",
		"/usr/bin/x y",
	} {
		got, err := launcher.GitConfig(helper)
		if !errors.Is(err, launcher.ErrUnsafeHelper) || got != nil {
			t.Errorf("GitConfig(%q) = %q, %v, want no configuration and ErrUnsafeHelper", helper, got, err)
		}
	}
}

// TestStepUserOwner checks that Owner is the step user and its group, with no
// argument and no fallback to the launcher user.
func TestStepUserOwner(t *testing.T) {
	t.Parallel()

	u := launcher.StepUser{UID: 3000, GID: 3100}
	if got, want := u.Owner(), (launcher.Owner{UID: 3000, GID: 3100}); got != want {
		t.Fatalf("Owner = %+v, want %+v", got, want)
	}
}

// TestParseRefusesAHostileStepUser is the table of the flags --step-uid and
// --step-gid. Each row gives launcher.ErrUsage. The range check and the
// grammar are the guards at the boundary of the command line.
//
// Removal test: remove the range check, and the row 4294967295 passes.
func TestParseRefusesAHostileStepUser(t *testing.T) {
	t.Parallel()

	base := []string{"dustpan-launcher", "run", "--server", "https://dustpan.example.com", "--handoff", "pipe"}

	tests := []struct {
		name string
		args []string
	}{
		{"a minus sign", []string{"--step-uid", "-1", "--step-gid", "3000"}},
		{"a plus sign", []string{"--step-uid", "+1", "--step-gid", "3000"}},
		{"hexadecimal", []string{"--step-uid", "0x10", "--step-gid", "3000"}},
		{"a leading zero", []string{"--step-uid", "03000", "--step-gid", "3000"}},
		{"no change value", []string{"--step-uid", "4294967295", "--step-gid", "3000"}},
		{"above 32 bits", []string{"--step-uid", "4294967296", "--step-gid", "3000"}},
		{"a group of no change value", []string{"--step-uid", "3000", "--step-gid", "4294967295"}},
		{"an empty value", []string{"--step-uid", "", "--step-gid", "3000"}},
		{"a space", []string{"--step-uid", " 3000", "--step-gid", "3000"}},
		{"a long value", []string{"--step-uid", strings.Repeat("9", 4096), "--step-gid", "3000"}},
		{"only the user", []string{"--step-uid", "3000"}},
		{"only the group", []string{"--step-gid", "3000"}},
		{"the user twice", []string{"--step-uid", "3000", "--step-uid", "3001", "--step-gid", "3000"}},
		{"the group twice", []string{"--step-uid", "3000", "--step-gid", "3000", "--step-gid", "3001"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := launcher.Parse(append(slices.Clone(base), tt.args...))
			if !errors.Is(err, launcher.ErrUsage) {
				t.Fatalf("Parse = %v, want ErrUsage", err)
			}
		})
	}
}

// TestParseReadsAStepUser checks the flags that are valid, also the largest
// value, and that the command line of a coordinator has them again.
func TestParseReadsAStepUser(t *testing.T) {
	t.Parallel()

	base := []string{"dustpan-launcher", "run", "--server", "https://dustpan.example.com", "--handoff", "pipe"}

	got, err := launcher.Parse(append(slices.Clone(base), "--step-uid", "3000", "--step-gid", "4294967294"))
	if err != nil {
		t.Fatalf("Parse = %v", err)
	}

	want := launcher.StepUser{UID: 3000, GID: 4294967294}
	if got.StepUser == nil || *got.StepUser != want {
		t.Fatalf("StepUser = %+v, want %+v", got.StepUser, want)
	}

	cmd := launcher.Command("/dustpan/bin", &got)
	if !slices.Contains(cmd, "--step-uid") || !slices.Contains(cmd, "4294967294") {
		t.Fatalf("Command = %v, want the step flags", cmd)
	}

	none, err := launcher.Parse(base)
	if err != nil || none.StepUser != nil {
		t.Fatalf("Parse with no flags = %+v, %v, want a nil StepUser", none.StepUser, err)
	}
}

// TestParseSelectsTheStepChildByName checks that the base name of the program
// selects the step child, that the name is the one the child expects, and that
// no flag or mode argument selects it.
func TestParseSelectsTheStepChildByName(t *testing.T) {
	t.Parallel()

	if launcher.StepChild != stepchild.Name {
		t.Fatalf("launcher.StepChild = %q, stepchild.Name = %q, want the same name", launcher.StepChild, stepchild.Name)
	}

	got, err := launcher.Parse([]string{"/proc/self/" + launcher.StepChild, "mkdir", "/r", "home"})
	if err != nil || got.Mode != launcher.ModeStepChild {
		t.Fatalf("Parse by name = %+v, %v, want the mode step-child", got, err)
	}

	if want := []string{"mkdir", "/r", "home"}; !slices.Equal(got.HelperArgs, want) {
		t.Fatalf("HelperArgs = %v, want %v", got.HelperArgs, want)
	}

	if _, err = launcher.Parse([]string{launcher.Binary, "step-child", "mkdir"}); !errors.Is(err, launcher.ErrUsage) {
		t.Fatalf("Parse by mode argument error = %v, want ErrUsage", err)
	}
}

// TestParseRefusesALongSecretsDir checks the limit of the memory volume
// directory, and that the limit follows from the shared constants.
//
// Removal test: remove the check, and the row of 56 bytes passes.
func TestParseRefusesALongSecretsDir(t *testing.T) {
	t.Parallel()

	if launcher.SocketFixedBytes != 52 || launcher.MaxSecretsDirBytes != 55 {
		t.Fatalf("budget = %d fixed and %d volume bytes, want 52 and 55",
			launcher.SocketFixedBytes, launcher.MaxSecretsDirBytes)
	}

	tests := []struct {
		name    string
		bytes   int
		wantErr bool
	}{
		{"the limit passes", launcher.MaxSecretsDirBytes, false},
		{"one byte more", launcher.MaxSecretsDirBytes + 1, true},
		{"a long path", 4096, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := "/" + strings.Repeat("a", tt.bytes-1)
			_, err := launcher.Parse([]string{
				"/dustpan/bin/dustpan-launcher", "run", "--server", server, "--handoff", "stdin",
				"--secrets-dir", dir,
			})

			if tt.wantErr && !errors.Is(err, launcher.ErrSecretsDirLong) {
				t.Fatalf("Parse error = %v, want ErrSecretsDirLong", err)
			}

			if tt.wantErr && !errors.Is(err, launcher.ErrUsage) {
				t.Fatalf("Parse error = %v, want ErrUsage", err)
			}

			if !tt.wantErr && err != nil {
				t.Fatalf("Parse error = %v, want none", err)
			}
		})
	}
}

// TestCommandWritesTheStepUser checks that a step user goes through Command and
// Parse, and that a value above the maximum is refused by Parse.
//
// Removal test: remove the write of --step-gid, and the row 3000:3000 fails.
func TestCommandWritesTheStepUser(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		user *launcher.StepUser
		bad  bool
	}{
		{"3000:3000", &launcher.StepUser{UID: 3000, GID: 3000}, false},
		{"4294967294:1", &launcher.StepUser{UID: 4294967294, GID: 1}, false},
		{"none", nil, false},
		{"4294967295:1", &launcher.StepUser{UID: 4294967295, GID: 1}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := launcher.Args{
				Mode: launcher.ModeRun, Server: "https://dustpan.example.com", Handoff: runner.HandoffPipe,
				Coordinator: "", CAFile: "", TokenFile: "", WorkDir: "", SecretsDir: "", Dest: "",
				HelperArgs: nil, StepUser: tt.user, AllowTLS12: false, TLS12Destinations: nil,
			}

			got, err := launcher.Parse(launcher.Command(launcher.DefaultBinDir, &a))
			if tt.bad {
				if !errors.Is(err, launcher.ErrUsage) {
					t.Fatalf("Parse = %v, want ErrUsage", err)
				}

				return
			}

			if err != nil || (got.StepUser == nil) != (tt.user == nil) ||
				(tt.user != nil && *got.StepUser != *tt.user) {
				t.Fatalf("Parse = %+v, %v, want the step user %v", got.StepUser, err, tt.user)
			}
		})
	}
}

// TestCheckSandboxSpecRefuses gives each hostile spec straight to the check.
//
// Removal test: remove the compare, and the first row passes.
func TestCheckSandboxSpecRefuses(t *testing.T) {
	t.Parallel()

	run := func(flags ...string) []string {
		return append([]string{
			"/dustpan/bin/dustpan-launcher", "run", "--server", "https://dustpan.example.com",
			"--handoff", "pipe",
		}, flags...)
	}

	tests := []struct {
		name     string
		iso      runner.Isolation
		args     []string
		uid, gid uint32
		ok       bool
	}{
		{
			"flags differ from the spec",
			runner.IsolationGVisor,
			run("--step-uid", "0", "--step-gid", "3000"),
			3000,
			3000,
			false,
		},
		{
			"flags with no spec user",
			runner.IsolationGVisor,
			run("--step-uid", "3000", "--step-gid", "3000"),
			0,
			0,
			false,
		},
		{
			"flags name another user",
			runner.IsolationGVisor,
			run("--step-uid", "4000", "--step-gid", "3000"),
			3000,
			3000,
			false,
		},
		{
			"flags name another group",
			runner.IsolationGVisor,
			run("--step-uid", "3000", "--step-gid", "4000"),
			3000,
			3000,
			false,
		},
		{"spec user with no flags", runner.IsolationGVisor, run(), 3000, 3000, false},
		{
			"kubernetes with matching values",
			runner.IsolationKubernetes,
			run("--step-uid", "3000", "--step-gid", "3000"),
			3000,
			3000,
			false,
		},
		{"a command line that Parse refuses", runner.IsolationGVisor, []string{"x", "bad"}, 0, 0, false},
		{"no command line", runner.IsolationGVisor, nil, 0, 0, false},
		{
			"matching step user",
			runner.IsolationGVisor,
			run("--step-uid", "3000", "--step-gid", "3001"),
			3000,
			3001,
			true,
		},
		{"no step user", runner.IsolationProcess, run(), 0, 0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			spec := runner.SandboxSpec{
				Name: "claim-a", Image: "img", Args: tt.args, Env: nil, ProxySocket: "", Deadline: 0, Grace: 0,
				MemoryVolumeSize: 0, CPU: 0, Memory: 0, StepUID: tt.uid, StepGID: tt.gid,
			}

			err := launcher.CheckSandboxSpec(tt.iso, &spec)
			if tt.ok && err != nil {
				t.Fatalf("CheckSandboxSpec = %v, want nil", err)
			}

			if !tt.ok && !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf("CheckSandboxSpec = %v, want ErrInvalid", err)
			}
		})
	}
}

// TestParseSelectsTheSweepHelperByName checks that the base name of the
// program selects the sweep helper with the two allowed lists, refuses each
// other list, and that the helper never starts as a flag mode.
func TestParseSelectsTheSweepHelperByName(t *testing.T) {
	t.Parallel()

	for _, list := range []string{"pid1", "subreaper"} {
		got, err := launcher.Parse([]string{"/proc/self/" + launcher.SweepHelper, list})
		if err != nil || got.Mode != launcher.ModeSweepHelper || len(got.HelperArgs) != 1 || got.HelperArgs[0] != list {
			t.Fatalf("Parse %q = %+v, %v, want the sweep helper mode", list, got, err)
		}
	}

	refused := [][]string{
		nil, {"all"}, {"pid1", "pid1"}, {"group", "77", "KILL"}, {"group", "1", "KILL"}, {"PID1"}, {""},
	}

	for _, rest := range refused {
		_, err := launcher.Parse(append([]string{launcher.SweepHelper}, rest...))
		if !errors.Is(err, launcher.ErrUsage) {
			t.Errorf("Parse %q: %v, want ErrUsage", rest, err)
		}
	}

	if _, err := launcher.Parse([]string{launcher.Binary, "sweep-helper", "pid1"}); !errors.Is(err, launcher.ErrUsage) {
		t.Errorf("Parse by mode name: %v, want ErrUsage", err)
	}
}

// TestHelpRequested checks which command lines ask for the usage text.
func TestHelpRequested(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		argv []string
		want bool
	}{
		{"--help", []string{"dustpan-launcher", "--help"}, true},
		{"-h", []string{"dustpan-launcher", "-h"}, true},
		{"run --help", []string{"dustpan-launcher", "run", "--help"}, true},
		{"copy -h", []string{"dustpan-launcher", "copy", "-h"}, true},
		{"no argument", []string{"dustpan-launcher"}, false},
		{"help as a flag value", []string{"dustpan-launcher", "run", "--server", "--help"}, false},
		{"too many arguments", []string{"dustpan-launcher", "run", "--help", "x"}, false},
		{"another mode", []string{"dustpan-launcher", "step-child", "--help"}, false},
		{"the OpenTofu helper", []string{"/x/" + launcher.HelperOpenTofu, "--help"}, false},
		{"the git helper", []string{"/x/" + launcher.HelperGit, "-h"}, false},
		{"the step child", []string{"/x/" + launcher.StepChild, "--help"}, false},
		{"the sweep helper", []string{"/x/" + launcher.SweepHelper, "--help"}, false},
	}

	for _, tt := range tests {
		if got := launcher.HelpRequested(tt.argv); got != tt.want {
			t.Errorf("%s: HelpRequested(%q) = %t, want %t", tt.name, tt.argv, got, tt.want)
		}
	}
}

// TestUsageNamesEachFlagAndDefault checks that the usage text names each flag
// that Parse accepts, and the defaults of the directories.
func TestUsageNamesEachFlagAndDefault(t *testing.T) {
	t.Parallel()

	text := launcher.Usage()

	for _, want := range []string{
		"--server", "--handoff", "--coordinator", "--ca-file", "--token-file", "--work-dir", "--secrets-dir",
		"--dest", "--step-uid", "--step-gid", "--allow-tls12", "--tls12-destinations",
		launcher.DefaultWorkDir, launcher.DefaultSecretsDir,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the usage text does not name %q", want)
		}
	}
}
