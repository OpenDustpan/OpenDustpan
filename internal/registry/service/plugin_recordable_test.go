package service_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// hostileValues are texts that no allowlist of a plugin name, a version or a
// platform part accepts.
func hostileValues(longest int) map[string]string {
	return map[string]string{
		"carriage return and line feed": "evil\r\nforged: yes",
		"upper case":                    "UPPER",
		"one byte over the longest":     strings.Repeat("a", longest+1),
		"empty":                         "",
		"non-ASCII":                     "café",
		"a slash":                       "a/b",
	}
}

// requestField is one text field of a plugin request, with the longest text
// that its allowlist accepts.
type requestField struct {
	name    string
	longest int
	set     func(*service.PluginRequest, string)
	of      func(service.PluginRequest) string
}

func setName(r *service.PluginRequest, v string)    { r.Name = v }
func setVersion(r *service.PluginRequest, v string) { r.Version = v }
func setOS(r *service.PluginRequest, v string)      { r.OS = v }
func setArch(r *service.PluginRequest, v string)    { r.Arch = v }

func getName(r service.PluginRequest) string    { return r.Name }
func getVersion(r service.PluginRequest) string { return r.Version }
func getOS(r service.PluginRequest) string      { return r.OS }
func getArch(r service.PluginRequest) string    { return r.Arch }

// TestRecordable_AllowlistOfEachField sends a hostile value to each field of
// the request, one field at a time, and checks that recordable returns an empty
// text for that field and keeps the valid fields. Each field has its own
// allowlist, so a check that is always true for one field fails one row.
func TestRecordable_AllowlistOfEachField(t *testing.T) {
	t.Parallel()

	rec := namespaceOf(acme, namespace.NewID(), fixtureNow())
	valid := service.PluginRequest{Namespace: acme, Name: dlName, Version: dlVersion, OS: "linux", Arch: "amd64"}

	if got := service.AllowedRequestFields(rec, valid); got != valid {
		t.Fatalf("recordable of a valid request = %+v, want %+v", got, valid)
	}

	fields := []requestField{
		{name: "name", longest: 64, set: setName, of: getName},
		{name: "version", longest: 32, set: setVersion, of: getVersion},
		{name: "os", longest: 32, set: setOS, of: getOS},
		{name: "arch", longest: 32, set: setArch, of: getArch},
	}

	for _, f := range fields {
		for label, value := range hostileValues(f.longest) {
			t.Run(f.name+": "+label, func(t *testing.T) {
				t.Parallel()

				req := valid
				f.set(&req, value)

				got := service.AllowedRequestFields(rec, req)
				if text := f.of(got); text != "" {
					t.Fatalf("recordable kept the %s %q, want an empty text", f.name, text)
				}

				// The other fields stay: the check of one field does not clear another.
				want := valid
				f.set(&want, "")

				if got != want {
					t.Fatalf("recordable = %+v, want %+v", got, want)
				}
			})
		}
	}
}

// TestRecordable_NamespaceIsTheRecord checks that the namespace of the result
// is the name of the record, never the text of the request.
func TestRecordable_NamespaceIsTheRecord(t *testing.T) {
	t.Parallel()

	rec := namespaceOf(acme, namespace.NewID(), fixtureNow())
	req := service.PluginRequest{Namespace: "other\r\nns", Name: dlName, Version: dlVersion, OS: "linux", Arch: "amd64"}

	if got := service.AllowedRequestFields(rec, req).Namespace; got != acme {
		t.Fatalf("namespace = %q, want %q", got, acme)
	}
}

// TestRecordPlugin_EntryHoldsNoHostileText sends a request with a hostile value
// in each field to recordPlugin alone. The entry holds no text of any of them:
// the guard of the entry does not rely on the route or on validPluginRequest.
func TestRecordPlugin_EntryHoldsNoHostileText(t *testing.T) {
	t.Parallel()

	const marker = "HOSTILE-MARKER"

	e := dlNew(t, nil)
	rec := namespaceOf(acme, e.ids[acme], e.now)
	hostile := service.PluginRequest{
		Namespace: acme,
		Name:      "A" + marker + "\r\n",
		Version:   marker + "\r\n",
		OS:        "L" + marker,
		Arch:      "A" + marker,
	}

	if !service.RecordPluginEntry(t.Context(), e.svc, e.caller, rec, hostile) {
		t.Fatal("recordPlugin did not write the entry")
	}

	got := dlOnlyEntry(t, e)

	if got.Namespace != acme || got.Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry = %+v, want a success entry in %s", got, acme)
	}

	for _, c := range got.Changes {
		if strings.Contains(c.Key+c.New, marker) {
			t.Fatalf("entry holds hostile text: %+v", c)
		}
	}

	for _, f := range []string{got.Version, got.Reason, got.Object} {
		if strings.Contains(f, marker) {
			t.Fatalf("entry holds hostile text: %q", f)
		}
	}

	if n := len(got.Changes); n != 0 {
		t.Fatalf("changes = %+v, want none: every field of the request is hostile", got.Changes)
	}

	if got.Version != "" {
		t.Fatalf("version = %q, want empty", got.Version)
	}
}

func TestRecordPlugin_NoCaller(t *testing.T) {
	t.Parallel()

	e := dlNew(t, nil)
	rec := namespaceOf(acme, e.ids[acme], e.now)
	var caller *service.Caller
	if service.RecordPluginEntry(t.Context(), e.svc, caller, rec, dlRequest(acme)) {
		t.Fatal("recorded a successful download with no caller")
	}

	entries := e.aud.serverEntries()
	if len(entries) != 1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].Subject != "anonymous" {
		t.Fatal("want one denial for an anonymous caller")
	}
}
