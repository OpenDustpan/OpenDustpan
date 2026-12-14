package profile_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/profile"
)

func TestCheckFileVariable(t *testing.T) {
	t.Parallel()

	accepted := []string{
		"AWS_SHARED_CREDENTIALS_FILE",
		"AWS_WEB_IDENTITY_TOKEN_FILE",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"KUBECONFIG",
		"ARM_CLIENT_CERTIFICATE_PATH",
		"ARM_CLIENT_ID_FILE_PATH",
		"ARM_CLIENT_SECRET_FILE_PATH",
		"ARM_OIDC_TOKEN_FILE_PATH",
	}

	refused := []string{
		"LD_PRELOAD",
		"LD_AUDIT",
		"PATH",
		"HOME",
		"LANG",
		"DUSTPAN_HELPER_SOCKET",
		"TF_CLI_CONFIG_FILE",
		"PULUMI_HOME",
		"GIT_CONFIG_GLOBAL",
		"HTTPS_PROXY",
		"https_proxy",
		"SSL_CERT_FILE",
		"AWS_CONFIG_FILE",
		"AWS_SECRET_ACCESS_KEY",
		"GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES",
		"kubeconfig",
		"KUBECONFIG_X",
		"X_KUBECONFIG",
		"KUBECONFIG=/tmp/x",
		"",
	}

	for _, name := range accepted {
		t.Run("accepts "+name, func(t *testing.T) {
			t.Parallel()

			if err := profile.CheckFileVariable(name); err != nil {
				t.Fatalf("CheckFileVariable(%q) = %v, want nil", name, err)
			}
		})
	}

	for _, name := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()

			err := profile.CheckFileVariable(name)
			if !errors.Is(err, profile.ErrInvalid) || !errors.Is(err, profile.ErrFileVariable) {
				t.Fatalf("CheckFileVariable(%q) = %v, want ErrInvalid and ErrFileVariable", name, err)
			}

			if strings.ContainsAny(err.Error(), "\n\r") {
				t.Fatalf("error %q has a line break", err)
			}
		})
	}
}
