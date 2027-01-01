package profile_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

func TestCheckRunVariable(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"AWS_REGION", "region", "_x", "GITHUB", "PATHS", "HOME_DIR", strings.Repeat("a", 128)} {
		if err := profile.CheckRunVariable(name); err != nil {
			t.Errorf("CheckRunVariable(%q) = %v, want nil", name, err)
		}
	}

	for _, name := range []string{
		"", "1A", "A B", "A=B", "A\nB", "A\x00", "é", strings.Repeat("a", 129), "A-B",
		"PATH", "HOME", "TMPDIR", "SHELL", "ENV", "BASH_ENV", "IFS", "NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP",
		"PERL5OPT", "RUBYOPT", "HTTP_PROXY", "https_proxy", "ALL_PROXY", "no_proxy", "FTP_PROXY", "KUBECONFIG",
		"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "GIT_CONFIG_COUNT", "SSH_AUTH_SOCK", "TF_CLI_ARGS", "TF_VAR_x",
		"TOFU_X", "PULUMI_ACCESS_TOKEN", "DUSTPAN_TEST_X", "OPENDUSTPAN_X", "RUNNER_X", "BASH_FUNC_x", "Path", "ld_preload",
		"NODE_PATH", "PYTHONHOME", "PYTHONUSERBASE", "PERL5LIB", "PERLLIB", "PERL5DB", "RUBYLIB", "JAVA_TOOL_OPTIONS",
		"JDK_JAVA_OPTIONS", "_JAVA_OPTIONS", "DOTNET_STARTUP_HOOKS", "GOFLAGS", "GCONV_PATH", "OPENSSL_CONF",
		"OPENSSL_MODULES", "OPENSSL_ENGINES", "XDG_DATA_HOME", "XDG_CONFIG_HOME", "npm_config_node_options",
	} {
		if err := profile.CheckRunVariable(name); !errors.Is(err, profile.ErrInvalid) {
			t.Errorf("CheckRunVariable(%q) = %v, want ErrInvalid", name, err)
		}
	}
}
