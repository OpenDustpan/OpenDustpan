package dustpan_test

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// pluginSpoolsKey is the key of the spool bound in the settings resource.
const pluginSpoolsKey = "max-plugin-spools"

// TestMaxPluginSpools_NegativeRefused proves that a negative bound of the plugin
// download spools stops the server: the registry wiring refuses it with
// ErrInvalidOption, with and without a registry store, and NewServer fails. It
// fails when the check of the wiring is removed.
func TestMaxPluginSpools_NegativeRefused(t *testing.T) {
	t.Parallel()

	for _, n := range []int{-1, -1 << 30} {
		st, blobs, _ := requireServerPorts(t)

		err := dustpan.NewRegistryServiceForTest(
			dustpan.WithNamespaceStore(st),
			dustpan.WithRegistry(st.Registry(), st.RegistryKeys()),
			dustpan.WithBlobStore(blobs),
			dustpan.WithAuthorizer(identity.AdminOnly{}),
			dustpan.WithMaxPluginSpools(n),
		)
		if !errors.Is(err, dustpan.ErrInvalidOption) || !strings.Contains(err.Error(), "WithMaxPluginSpools") {
			t.Fatalf("registry service with %d spools = %v, want ErrInvalidOption that names the option", n, err)
		}

		err = dustpan.NewRegistryServiceForTest(dustpan.WithMaxPluginSpools(n))
		if !errors.Is(err, dustpan.ErrInvalidOption) {
			t.Fatalf("registry wiring with no registry store and %d spools = %v, want ErrInvalidOption", n, err)
		}

		p := newPorts(t)
		opts := append(fullServerOptions(t, p.st, p.blobs, p.authn),
			dustpan.WithRegistry(p.st.Registry(), p.st.RegistryKeys()),
			dustpan.WithMaxPluginSpools(n),
		)

		if _, err = dustpan.NewServer(opts...); err == nil {
			t.Fatalf("NewServer with %d spools started", n)
		}
	}

	st, blobs, _ := requireServerPorts(t)

	for _, n := range []int{0, 1, 64} {
		err := dustpan.NewRegistryServiceForTest(
			dustpan.WithNamespaceStore(st),
			dustpan.WithRegistry(st.Registry(), st.RegistryKeys()),
			dustpan.WithBlobStore(blobs),
			dustpan.WithAuthorizer(identity.AdminOnly{}),
			dustpan.WithMaxPluginSpools(n),
		)
		if err != nil {
			t.Fatalf("registry service with %d spools = %v, want nil", n, err)
		}
	}
}

// TestMaxPluginSpoolsPerPrincipal_NegativeRefused proves that a negative bound
// of the spools of one principal stops the server. It fails when the check of
// the wiring is removed.
func TestMaxPluginSpoolsPerPrincipal_NegativeRefused(t *testing.T) {
	t.Parallel()

	err := dustpan.NewRegistryServiceForTest(dustpan.WithMaxPluginSpoolsPerPrincipal(-1))
	if !errors.Is(err, dustpan.ErrInvalidOption) || !strings.Contains(err.Error(), "WithMaxPluginSpoolsPerPrincipal") {
		t.Fatalf("registry wiring with a negative share = %v, want ErrInvalidOption that names the option", err)
	}
}

// TestMaxPluginSpools_InSettingsAPI proves that the settings resource shows the
// spool bound with its value and its source: the effective default 8 with the
// source default, and a value of the static layer with its source.
func TestMaxPluginSpools_InSettingsAPI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		static setting.Static
		value  float64
		source string
	}{
		{"the default", nil, 8, "default"},
		{"a value from the environment", settingtest.StaticMap{
			pluginSpoolsKey: {Source: setting.SourceEnv, Value: "3", By: "DUSTPAN_MAX_PLUGIN_SPOOLS"},
		}, 3, "env"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := newPorts(t)
			opts := append(fullServerOptions(t, p.st, p.blobs, p.authn),
				dustpan.WithRegistry(p.st.Registry(), p.st.RegistryKeys()),
				dustpan.WithSettings(p.st.SettingStore(), cli.SettingDeclarations(), tc.static),
				dustpan.WithIdempotencyStore(p.st.Idempotency(testWrapper(t))),
			)

			// The default row sets no option, so the value comes from the
			// declaration. The other row sets the option as the binary does.
			if tc.static != nil {
				opts = append(opts, dustpan.WithMaxPluginSpools(int(tc.value)))
			}

			srv, err := dustpan.NewServer(opts...)
			if err != nil {
				t.Fatalf("new server: %v", err)
			}

			ts := httptest.NewServer(startedHandler(t, srv))
			t.Cleanup(ts.Close)

			doc, _ := readSettings(t, ts.URL)

			item := itemOf(t, doc, pluginSpoolsKey)
			if item.Value != tc.value || item.Source != tc.source || item.Apply != "restart" {
				t.Fatalf(
					"%s = %+v, want value %v, source %s and apply restart",
					pluginSpoolsKey,
					item,
					tc.value,
					tc.source,
				)
			}
		})
	}
}
