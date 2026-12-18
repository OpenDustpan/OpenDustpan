package runnerpools_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// refusedEntries returns the denied entries of the saves of the proxy
// settings that the handler kept.
func refusedEntries(e *settingsEnv) []audit.Entry {
	var out []audit.Entry

	all := e.audit.denied()
	for i := range all {
		if all[i].Outcome == audit.OutcomeDenied {
			out = append(out, all[i])
		}
	}

	return out
}

// TestProxySettingsSaveRefusesTextThatADecodeChanges is the hostile table of
// the text layer of the handler. A body with a byte that is not valid UTF-8,
// or with a lone surrogate escape, gets 400, saves nothing and keeps no part
// of itself in the answer.
func TestProxySettingsSaveRefusesTextThatADecodeChanges(t *testing.T) {
	t.Parallel()

	const prefix = `{"upstreamProxy":"https://proxy.example.com","upstreamCredential":{"username":"u","password":"`

	tests := []struct {
		name string
		body string
	}{
		{"invalid byte in the password", prefix + "ab\xffcd\"}}"},
		{"truncated sequence in the password", prefix + "ab\xe2\x82\"}}"},
		{"overlong sequence in the user name", strings.Replace(prefix, `"u"`, "\"u\xc0\xaf\"", 1) + "p\"}}"},
		{"lone high surrogate escape", prefix + `ab\ud800cd"}}`},
		{"lone low surrogate escape", prefix + `ab\udc00cd"}}`},
		{"invalid byte in an unknown field name", `{"allowedRanges":[],"x\xff":1}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSettingsEnv(t, identity.AdminOnly{})

			status, _, body := e.do(put(tc.body))
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", status, body)
			}

			if strings.Contains(string(body), "ab") || strings.Contains(string(body), "\xff") {
				t.Errorf("answer %q holds a part of the body", body)
			}

			status, _, saved := e.do(get())
			if status != http.StatusOK || !strings.Contains(string(saved), `"credentialSet":false`) {
				t.Errorf("a refused save changed the settings: %d %s", status, saved)
			}

			got := refusedEntries(e)
			if len(got) != 1 {
				t.Fatalf("denied entries = %d, want 1", len(got))
			}
		})
	}
}

// TestProxySettingsSaveRefusesBadHost is the hostile table of the host layer
// of the handler: a long host and a host that is not a DNS name or an address.
func TestProxySettingsSaveRefusesBadHost(t *testing.T) {
	t.Parallel()

	const rule = "upstreamProxy: use a host name of 1 to 253 characters with letters, digits and hyphens, or an IP address."

	tests := []struct {
		name string
		host string
	}{
		{"10 kB host", strings.Repeat("a", 10_000) + ".example"},
		{"label over 63 characters", strings.Repeat("a", 64) + ".example"},
		{"underscore", "ZZ_marker.example"},
		{"empty label", "ZZ-marker..example"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSettingsEnv(t, identity.AdminOnly{})

			status, _, body := e.do(put(`{"upstreamProxy":"http://` + tc.host + `:3128"}`))
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %.200s", status, body)
			}

			if strings.Contains(string(body), "ZZ") || strings.Contains(string(body), "aaaa") {
				t.Errorf("answer holds the host: %.200s", body)
			}

			if !strings.Contains(string(body), "runner request is not valid: "+rule) && tc.host[0] != 'a' {
				t.Errorf("answer %.300s does not name the rule", body)
			}
		})
	}
}

// TestProxySettingsRefusedSaveWritesOneEntry proves that each refusal of a
// save writes one denied entry that names the field and holds no value.
func TestProxySettingsRefusedSaveWritesOneEntry(t *testing.T) {
	t.Parallel()

	const marker = "ZZ-marker"

	tests := []struct {
		name  string
		req   settingsRequest
		field string
	}{
		{"range", put(`{"allowedRanges":["` + marker + `"]}`), "allowedRanges"},
		{"upstream host", put(`{"upstreamProxy":"http://` + marker + `_x.example"}`), "upstreamProxy"},
		{
			"user name", put(`{"upstreamProxy":"https://proxy.example.com",` +
				`"upstreamCredential":{"username":"` + marker + `:x","password":"p"}}`),
			"upstreamCredential.username",
		},
		{"invalid UTF-8", put("{\"allowedRanges\":[\"" + marker + "\xff\"]}"), "body"},
		{"not JSON", put(marker), "body"},
		{"content type", withType(put(`{}`), "text/plain"), "contentType"},
		{"too large", put(`{"upstreamProxy":"` + strings.Repeat("a", 17<<10) + `"}`), "body"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSettingsEnv(t, identity.AdminOnly{})

			status, _, _ := e.do(tc.req)
			if status < 400 || status >= 500 {
				t.Fatalf("status = %d, want a 4xx answer", status)
			}

			got := refusedEntries(e)
			if len(got) != 1 {
				t.Fatalf("denied entries = %d, want 1", len(got))
			}

			checkRefusedEntry(t, &got[0], tc.field, marker)
		})
	}
}

// checkRefusedEntry checks that entry names field and holds no marker.
func checkRefusedEntry(t *testing.T, entry *audit.Entry, field, marker string) {
	t.Helper()

	var got string

	for _, c := range entry.Changes {
		if c.Key == "field" {
			got = c.New
		}

		if strings.Contains(c.New, marker) || strings.Contains(c.Key, marker) {
			t.Errorf("change %q holds the value", c.Key)
		}
	}

	if got != field {
		t.Errorf("field = %q, want %q", got, field)
	}

	if entry.Reason == "" || strings.Contains(entry.Reason, marker) || entry.Subject == "" {
		t.Errorf("entry reason %q or subject %q is not valid", entry.Reason, entry.Subject)
	}
}

// TestProxySettingsAcceptedSaveWritesNoDeniedEntry keeps the entry for a
// refusal only.
func TestProxySettingsAcceptedSaveWritesNoDeniedEntry(t *testing.T) {
	t.Parallel()

	e := newSettingsEnv(t, identity.AdminOnly{})

	if status, _, body := e.do(put(`{"upstreamProxy":"https://proxy.example.com:3128"}`)); status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, body)
	}

	if got := refusedEntries(e); len(got) != 0 {
		t.Fatalf("denied entries = %d, want 0", len(got))
	}
}
