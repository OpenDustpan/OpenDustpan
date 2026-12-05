package server_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/clientip"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
)

// patchFrom sends a merge patch to the installation settings as a caller at 198.51.100.7.
func (e settingsEnv) patchFrom(t *testing.T, ifMatch, body string) response {
	t.Helper()

	ctx := clientip.WithAddr(t.Context(), netip.MustParseAddr("198.51.100.7"))
	req := httptest.NewRequestWithContext(ctx, http.MethodPatch, settingsURL, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", mergePatchType)
	req.Header.Set("If-Match", ifMatch)
	req.Header.Set(idempotent.Header, sessionKey())

	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)

	return response{status: rec.Code, header: rec.Header(), body: rec.Body.String()}
}

// TestSettingsPatchRefusesAnIPAllowlistLockout sends hostile patches directly
// to the check of the settings handler. Each patch would leave the lists on
// with an installation list that denies every credentialed request or the
// caller. Each answer is a 400 with the fixed code, writes one entry with the
// outcome denied, and leaves the settings as they were.
func TestSettingsPatchRefusesAnIPAllowlistLockout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
		code string
	}{
		{"on with no list", `{"ipAllowlist.enabled":true}`, "ip-allowlist.empty-list"},
		{
			"on with an empty list",
			`{"ipAllowlist.enabled":true,"ipAllowlist.installation":""}`,
			"ip-allowlist.empty-list",
		},
		{
			"on with a list that excludes the caller",
			`{"ipAllowlist.enabled":true,"ipAllowlist.installation":"203.0.113.0/24"}`,
			"ip-allowlist.caller-not-listed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newSettingsEnvWith(t, limitRegistry(t), nil)
			r := e.patchFrom(t, `"0"`, tt.body)

			wantSettingsStatus(t, r, http.StatusBadRequest)

			if !strings.Contains(r.body, `"errorCode":"`+tt.code+`"`) ||
				!strings.Contains(r.body, "ipAllowlist.installation") {
				t.Fatalf("body = %s", r.body)
			}

			entries := serverEntries(t, e.st)
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason != tt.code {
				t.Fatalf("entries = %+v, want one entry with outcome denied and reason %q", entries, tt.code)
			}

			after := e.do(t, getCall(settingsURL))
			if after.header.Get("ETag") != `"0"` {
				t.Fatalf(
					"ETag after the refusal = %q, want \"0\": the change must write nothing",
					after.header.Get("ETag"),
				)
			}
		})
	}
}

// TestSettingsPatchAcceptsAnIPAllowlistThatAdmitsTheCaller proves that the
// check refuses only the lockout: the same patch with the caller in the list
// succeeds, and a patch that turns the lists off succeeds with no list.
func TestSettingsPatchAcceptsAnIPAllowlistThatAdmitsTheCaller(t *testing.T) {
	t.Parallel()

	e := newSettingsEnvWith(t, limitRegistry(t), nil)

	r := e.patchFrom(t, `"0"`,
		`{"ipAllowlist.enabled":true,"ipAllowlist.installation":"198.51.100.0/24"}`)
	wantSettingsStatus(t, r, http.StatusOK)

	// Removing the list while the lists stay on is a lockout, with the lists on.
	r = e.patchFrom(t, `"1"`, `{"ipAllowlist.installation":null}`)
	wantSettingsStatus(t, r, http.StatusBadRequest)

	// The recovery step: turn the lists off first.
	r = e.patchFrom(t, `"1"`, `{"ipAllowlist.enabled":false}`)
	wantSettingsStatus(t, r, http.StatusOK)
}

// overlayStore is a setting.Store that shows extra database values on each
// read, and fails the reads from failFrom on. A zero failFrom never fails.
type overlayStore struct {
	setting.Store

	values   map[string]string
	failFrom int
	reads    *atomic.Int32
}

// errSettingsRead is the failure of overlayStore.
var errSettingsRead = errors.New("settings read failed")

// Load implements setting.Store.
func (o overlayStore) Load(ctx context.Context, scope setting.Scope) (setting.Stored, error) {
	if n := int(o.reads.Add(1)); o.failFrom != 0 && n >= o.failFrom {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, errSettingsRead
	}

	stored, err := o.Store.Load(ctx, scope)
	if err != nil {
		return setting.Stored{Values: nil, Revision: 0, Digest: ""}, fmt.Errorf("load: %w", err)
	}

	values := maps.Clone(stored.Values)
	if values == nil {
		values = map[string]string{}
	}

	maps.Copy(values, o.values)
	stored.Values = values

	return stored, nil
}

// TestSettingsPatchRefusesAnIPAllowlistLockoutFromHostileState sends hostile
// states to the request path: a stored list that does not decode and a locked
// switch. The checks of the value and the write refuse a hostile patch value
// first, so the internal test of the check sends the other states. Each answer
// is a 400 with the code of its row. The locked-switch row is
// also an edit of a locked key: it must get the lock-out refusal, not the
// locked conflict.
func TestSettingsPatchRefusesAnIPAllowlistLockoutFromHostileState(t *testing.T) {
	t.Parallel()

	lockedOn := settingtest.StaticMap{ipallow.SettingEnabled: {
		Source: setting.SourceFlag, Value: "true", By: "WithIPAllowlists",
	}}

	tests := []struct {
		name   string
		stored map[string]string
		static setting.Static
		body   string
		code   string
	}{
		{
			"a stored list that does not decode, with a patch that turns the switch on",
			map[string]string{ipallow.SettingInstallation: "not-a-cidr"},
			nil,
			`{"ipAllowlist.enabled":true}`,
			"ip-allowlist.empty-list",
		},
		{
			// A locked key other than the switch, with a list that leaves out the
			// caller (198.51.100.7): the write is a lock-out and an edit of a
			// locked key at once.
			"a locked key other than the switch, with a list that leaves out the caller",
			nil,
			settingtest.StaticMap{settingtest.KeyLimit: settingtest.File("3")},
			`{"` + settingtest.KeyLimit + `":4,"ipAllowlist.enabled":true,"ipAllowlist.installation":"203.0.113.0/24"}`,
			"ip-allowlist.caller-not-listed",
		},
		{
			"a locked switch that a patch turns off with no list",
			nil, lockedOn,
			`{"ipAllowlist.enabled":false,"ipAllowlist.installation":""}`,
			"ip-allowlist.empty-list",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			wrap := func(s setting.Store) setting.Store {
				return overlayStore{Store: s, values: tt.stored, failFrom: 0, reads: new(atomic.Int32)}
			}

			e := newSettingsEnvStore(t, limitRegistry(t), tt.static, wrap)
			r := e.patchFrom(t, `"0"`, tt.body)

			wantSettingsStatus(t, r, http.StatusBadRequest)

			if !strings.Contains(r.body, `"errorCode":"`+tt.code+`"`) {
				t.Fatalf("body = %s, want %s", r.body, tt.code)
			}

			// A write that is a lock-out and also an edit of a locked key gets the
			// lock-out refusal (400), not the locked conflict (409): the lock-out
			// check runs before the write.
			entries := serverEntries(t, e.st)
			if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied ||
				entries[0].Reason != tt.code {
				t.Fatalf("entries = %+v, want one denied entry with reason %s", entries, tt.code)
			}
		})
	}
}

// TestSettingsPatchRefusesWhenTheSettingsCannotBeRead proves the fail-closed
// step of the read: when the check cannot read the current settings, the
// patch is refused and nothing is written.
func TestSettingsPatchRefusesWhenTheSettingsCannotBeRead(t *testing.T) {
	t.Parallel()

	t.Run("the first read fails", func(t *testing.T) {
		t.Parallel()

		wrap := func(s setting.Store) setting.Store {
			return overlayStore{Store: s, values: nil, failFrom: 1, reads: new(atomic.Int32)}
		}

		e := newSettingsEnvStore(t, limitRegistry(t), nil, wrap)
		r := e.patchFrom(t, `"0"`,
			`{"ipAllowlist.enabled":true,"ipAllowlist.installation":"198.51.100.0/24"}`)

		if r.status < http.StatusInternalServerError {
			t.Fatalf("status = %d %s, want a server error", r.status, r.body)
		}

		stored, err := e.st.SettingStore().Load(t.Context(), setting.InstallationScope())
		if err != nil {
			t.Fatalf("load: %v", err)
		}

		if stored.Revision != 0 {
			t.Fatalf("revision after the refusal = %d, want 0: the change must write nothing", stored.Revision)
		}
	})
}
