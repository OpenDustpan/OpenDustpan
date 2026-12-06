package dustpan_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// switchInstallationList is the installation list of the switch tests. The
// test client comes from 127.0.0.1, which is outside it.
const switchInstallationList = "198.51.100.0/24"

// switchSeed stores the settings of a switch test before the server starts.
type switchSeed func(t *testing.T, st *sqlite.Store)

// seedSwitchOn stores the switch as true with the installation list.
func seedSwitchOn(t *testing.T, st *sqlite.Store) {
	t.Helper()

	enableInstallationList(t, st.SettingStore(), switchInstallationList)
}

// seedListOnly stores the installation list and no value of the switch.
func seedListOnly(t *testing.T, st *sqlite.Store) {
	t.Helper()

	dustpan.SeedInstallationList(t, st, switchInstallationList)
}

// startSwitchServer starts a server with the settings resource and the IP
// allowlist store over a new store. seed stores the settings before the start,
// and extra holds the options, such as the lock. It answers the server and the
// ports.
func startSwitchServer(t *testing.T, seed switchSeed, extra ...dustpan.Option) (*httptest.Server, ports) {
	t.Helper()

	p := newPorts(t)
	seed(t, p.st)

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithSettings(p.st.SettingStore(), nil, nil),
		dustpan.WithIdempotencyStore(p.st.Idempotency(testWrapper(t))),
		dustpan.WithIPAllowlistStore(p.st),
	)

	srv, err := dustpan.NewServer(append(opts, extra...)...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)

	return ts, p
}

// getSettingsStatus answers the status and the body of GET of the settings
// resource with the administrator token.
func getSettingsStatus(t *testing.T, base string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+settingsPath, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+adminToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", settingsPath, err)
	}

	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close body: %v", closeErr)
		}
	}()

	var body strings.Builder
	buf := make([]byte, 4096)

	for {
		n, readErr := resp.Body.Read(buf)
		body.Write(buf[:n])

		if readErr != nil {
			break
		}
	}

	return resp.StatusCode, body.String()
}

// TestIPAllowlistLockOffBeatsTheSetting proves that the option
// WithIPAllowlists(false) locks the switch off although the database holds
// true: the request from an address outside the installation list passes, the
// resource shows the switch false and locked, and a change of the switch is
// refused with 409.
func TestIPAllowlistLockOffBeatsTheSetting(t *testing.T) {
	t.Parallel()

	ts, _ := startSwitchServer(t, seedSwitchOn, dustpan.WithIPAllowlists(false))

	doc, etag := readSettings(t, ts.URL)

	item := itemOf(t, doc, ipallow.SettingEnabled)
	if on, ok := item.Value.(bool); !ok || on || !item.Locked {
		t.Fatalf("%s = %+v, want false and locked", ipallow.SettingEnabled, item)
	}

	status, body := patchSettings(t, ts.URL, etag, `{"ipAllowlist.enabled":true}`)
	if status != http.StatusConflict || !strings.Contains(body, ipallow.SettingEnabled) {
		t.Fatalf("PATCH of the locked switch = %d %s, want 409 that names the key", status, body)
	}
}

// TestIPAllowlistLockOnBeatsTheSetting proves that the option
// WithIPAllowlists(true) locks the switch on although the database holds no
// value: the request from an address outside the installation list is refused
// before the credential, and the resource cannot be read from there.
func TestIPAllowlistLockOnBeatsTheSetting(t *testing.T) {
	t.Parallel()

	ts, _ := startSwitchServer(t, seedListOnly, dustpan.WithIPAllowlists(true))

	status, body := getSettingsStatus(t, ts.URL)
	if status != http.StatusForbidden || !strings.Contains(body, `"errorCode":"access.ip-not-allowed"`) {
		t.Fatalf("GET with the switch locked on = %d %s, want 403 with access.ip-not-allowed", status, body)
	}
}

// TestIPAllowlistNoLockFollowsTheSetting proves that a start without the lock
// reads the switch from the database: with the switch stored on, the request
// from an address outside the list is refused, and with no stored value it
// passes.
func TestIPAllowlistNoLockFollowsTheSetting(t *testing.T) {
	t.Parallel()

	on, _ := startSwitchServer(t, seedSwitchOn)

	if status, body := getSettingsStatus(t, on.URL); status != http.StatusForbidden {
		t.Fatalf("GET with the switch stored on = %d %s, want 403", status, body)
	}

	off, _ := startSwitchServer(t, seedListOnly)

	if status, body := getSettingsStatus(t, off.URL); status != http.StatusOK {
		t.Fatalf("GET with the switch off = %d %s, want 200", status, body)
	}
}

// serverEntriesOf returns the entries of the installation scope of the store
// that the start of the server wrote for the switch of the IP allowlists.
func serverEntriesOf(t *testing.T, p ports) []audit.Entry {
	t.Helper()

	list, err := p.st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the entries of the installation scope: %v", err)
	}

	var out []audit.Entry

	for i := range list.Entries {
		e := &list.Entries[i]
		if e.Channel == audit.ChannelStartup && e.Action == string(identity.ActionServerManageSettings) &&
			e.ValuePath == "/ip-allowlists/enabled" {
			out = append(out, *e)
		}
	}

	return out
}

// TestIPAllowlistLockOffIsRecordedAtStart proves that a lock to off writes one
// audit entry in the installation scope at each start, and that a lock to on or
// no lock writes none.
func TestIPAllowlistLockOffIsRecordedAtStart(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		opts []dustpan.Option
		want int
	}{
		{name: "a lock to off", opts: []dustpan.Option{dustpan.WithIPAllowlists(false)}, want: 1},
		{name: "a lock to on", opts: []dustpan.Option{dustpan.WithIPAllowlists(true)}, want: 0},
		{name: "no lock", opts: nil, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, p := startSwitchServer(t, seedListOnly, tc.opts...)

			entries := serverEntriesOf(t, p)
			if len(entries) != tc.want {
				t.Fatalf("start entries of the lock = %d, want %d", len(entries), tc.want)
			}

			if tc.want == 0 {
				return
			}

			e := entries[0]
			if e.Kind != audit.KindSecurity || len(e.Changes) != 1 || e.Changes[0].Key != ipallow.SettingEnabled ||
				e.Changes[0].New != "false" {
				t.Fatalf(
					"lock entry = %+v, want a security entry for %s with the value false",
					e,
					ipallow.SettingEnabled,
				)
			}
		})
	}
}
