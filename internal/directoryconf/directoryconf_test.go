package directoryconf_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/directoryconf"
)

// settings returns settings with a value in each field.
func settings() *directoryconf.Settings {
	return &directoryconf.Settings{
		URL: "ldaps://dir.example.org", Subject: "objectGUID", BindDN: "cn=dustpan", PasswordRef: "env:BIND",
		BaseDN: "dc=example", UserFilter: "(uid={user})", UserNameAttribute: "uid", EmailAttribute: "mail",
		NameAttribute: "cn", CABundle: "certificates", DisabledAttribute: "locked", Groups: "search",
		GroupBaseDN: "ou=groups", GroupFilter: "(cn=*)", GroupMemberAttribute: "member",
		GroupMemberOfAttribute: "memberOf", GroupNameAttribute: "cn", DisabledValues: []string{"<a>", "b"},
		DisabledMask: 1<<64 - 1, SubjectFailureLimit: 7, StartTLS: true,
	}
}

// TestDocument checks that each field survives the document, and that a text that
// JSON would change is refused.
func TestDocument(t *testing.T) {
	t.Parallel()

	want := settings()

	for i, v := 0, reflect.ValueOf(*want); i < v.NumField(); i++ {
		if v.Field(i).IsZero() {
			t.Errorf("the test sets no value for %s", v.Type().Field(i).Name)
		}
	}

	doc, err := want.Document()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	got, err := directoryconf.Parse(doc)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("settings = %+v, %v; want %+v", got, err, want)
	}

	// The names of a change are the names of the settings.
	change, err := directoryconf.ParseChange(doc)
	if err != nil {
		t.Fatalf("parse the settings as a change: %v", err)
	}

	again, err := change.Document()
	if err != nil || string(again) != string(doc) {
		t.Errorf("change = %s, %v; want %s", again, err, doc)
	}

	bad := settings()
	bad.BindDN = "cn=\xff"

	if _, err := bad.Document(); !errors.Is(err, directoryconf.ErrDocument) {
		t.Errorf("a text that is not UTF-8: %v, want ErrDocument", err)
	}
}

// TestParseHostile sends documents that no part of the server writes.
func TestParseHostile(t *testing.T) {
	t.Parallel()

	const marker = "value-of-the-test"

	for name, doc := range map[string]string{
		"no document":         "",
		"null":                "null",
		"a list":              "[]",
		"a text":              `"` + marker + `"`,
		"an unknown field":    `{"` + marker + `":true}`,
		"a field of a type":   `{"subject":{"a":"` + marker + `"}}`,
		"two documents":       `{"subject":"a"}{"subject":"b"}`,
		"text after it":       `{"subject":"a"} ` + marker,
		"half a document":     `{"subject":"` + marker,
		"a text of bytes":     "{\"subject\":\"\xff\"}",
		"a negative mask":     `{"disabledMask":-1}`,
		"a document too long": `{"subject":"` + strings.Repeat("a", 1<<20) + `"}`,
	} {
		_, settingsErr := directoryconf.Parse(json.RawMessage(doc))
		_, changeErr := directoryconf.ParseChange(json.RawMessage(doc))

		for _, err := range []error{settingsErr, changeErr} {
			if !errors.Is(err, directoryconf.ErrDocument) || strings.Contains(err.Error(), marker) {
				t.Errorf("%s: %v, want ErrDocument with no value", name, err)
			}
		}
	}
}

// TestSameTrustGuardsEachSetting proves that each field of the settings is in one of two
// groups: a change of a guarded field is a change of trust, and a change of a harmless
// field is not. A new field fails this test until a person puts it in a group.
func TestSameTrustGuardsEachSetting(t *testing.T) {
	t.Parallel()

	harmless := []string{"UserNameAttribute", "EmailAttribute", "NameAttribute"}
	guarded := []string{
		"URL", "Subject", "BindDN", "PasswordRef", "BaseDN", "UserFilter", "CABundle", "DisabledAttribute", "Groups",
		"GroupBaseDN", "GroupFilter", "GroupMemberAttribute", "GroupMemberOfAttribute", "GroupNameAttribute",
		"DisabledValues", "DisabledMask", "SubjectFailureLimit", "StartTLS",
	}

	fields := reflect.VisibleFields(reflect.TypeFor[directoryconf.Settings]())
	if len(fields) != len(harmless)+len(guarded) {
		t.Errorf("the settings have %d fields and the groups %d", len(fields), len(harmless)+len(guarded))
	}

	for _, f := range fields {
		if slices.Contains(harmless, f.Name) == slices.Contains(guarded, f.Name) {
			t.Errorf("%s is not in exactly one group", f.Name)
		}

		var before, after directoryconf.Settings

		change(t, reflect.ValueOf(&after).Elem().FieldByIndex(f.Index))

		if got := before.SameTrust(&after); got != slices.Contains(harmless, f.Name) {
			t.Errorf("a change of %s keeps the trust = %t", f.Name, got)
		}
	}
}

// change gives the field v another value than its zero value.
func change(t *testing.T, v reflect.Value) {
	t.Helper()

	switch {
	case v.Kind() == reflect.String:
		v.SetString("x")
	case v.Kind() == reflect.Bool:
		v.SetBool(true)
	case v.CanInt():
		v.SetInt(1)
	case v.CanUint():
		v.SetUint(1)
	case v.Kind() == reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	default:
		t.Fatalf("no value for the kind %s", v.Kind())
	}
}
