package codec_test

import (
	"encoding/json"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// TestDirectoryColumns sends columns and settings that the constraint of the table
// and the validation of a provider refuse straight to the codec, which refuses them
// alone.
func TestDirectoryColumns(t *testing.T) {
	t.Parallel()

	p := sessiontest.NewDirectoryConfig("corp", "ldaps://dir.example.org")

	good, err := codec.ToProviderConfigRow(p)
	if err != nil || good.DirectoryURL != "ldaps://dir.example.org" {
		t.Fatalf("columns = %q, %v; want the URL in its column", good.DirectoryURL, err)
	}

	if !codec.ReadableDirectory(good.Mode, good.DirectoryURL, good.DirectorySettings) {
		t.Error("the columns of a good provider are not readable")
	}

	p.Directory = json.RawMessage(`{"subject":"entryUUID"}`)
	if _, err := codec.ToProviderConfigRow(p); err == nil {
		t.Error("columns of settings with no URL = nil, want an error")
	}

	for name, columns := range map[string][2]string{
		"no URL":                     {"", good.DirectorySettings},
		"no settings":                {good.DirectoryURL, ""},
		"no columns":                 {"", ""},
		"a second URL":               {good.DirectoryURL, `{"url":"ldaps://evil.example.org"}`},
		"a field of another version": {good.DirectoryURL, `{"newField":1}`},
	} {
		row := good
		row.DirectoryURL, row.DirectorySettings = columns[0], columns[1]

		if codec.ReadableDirectory(row.Mode, row.DirectoryURL, row.DirectorySettings) {
			t.Errorf("%s: the columns are readable, want not", name)
		}

		got := codec.FromProviderConfigRow(row)
		if !got.SettingsRefused() {
			t.Errorf("%s: provider = %+v; want it with no settings", name, got)
		}

		row.Mode = string(session.ModeOIDC)
		got = codec.FromProviderConfigRow(row)
		if slices.Contains(got.Unreadable, session.SettingDirectory) != (name != "no columns") {
			t.Errorf("%s in the mode oidc: unreadable = %v, want the directory %t",
				name, got.Unreadable, name != "no columns")
		}
	}
}
