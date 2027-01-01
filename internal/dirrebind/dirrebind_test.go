package dirrebind_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// rebindTime is the time of each rebind of these tests.
func rebindTime() time.Time { return time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC) }

// TestNewDirectoryRebind sends hostile input to the constructor. No error may
// hold the URL, because a URL can hold a password.
func TestNewDirectoryRebind(t *testing.T) {
	t.Parallel()

	const good, reason = "ldaps://ldap.example.org", "the directory moved"

	for name, tc := range map[string]struct {
		want            error
		id, url, reason string
	}{
		"a good request":          {want: nil, id: "corp", url: good, reason: reason},
		"no ID":                   {want: session.ErrInvalidProvider, id: "", url: good, reason: reason},
		"an ID with a colon":      {want: session.ErrInvalidProvider, id: "corp:alice", url: good, reason: reason},
		"an ID with a wildcard":   {want: session.ErrInvalidProvider, id: "corp%", url: good, reason: reason},
		"an ID with a line break": {want: session.ErrInvalidProvider, id: "corp\n", url: good, reason: reason},
		"no URL":                  {want: session.ErrDirectoryURL, id: "corp", url: "", reason: reason},
		"another scheme":          {want: session.ErrDirectoryURL, id: "corp", url: "https://secret.example", reason: reason},
		"credentials in the URL":  {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://u@secret.example", reason: reason},
		"a path":                  {want: session.ErrDirectoryURL, id: "corp", url: good + "/dc=secret", reason: reason},
		"port 0":                  {want: session.ErrDirectoryURL, id: "corp", url: good + ":0", reason: reason},
		"a mark that turns text":  {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://secret%E2%80%AE.example", reason: reason},
		"a C1 control":            {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://secret%C2%85.example", reason: reason},
		"bytes that are no text":  {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://secret%FF.example", reason: reason},
		"markup in the host":      {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://<b>secret", reason: reason},
		"a quote in the host":     {want: session.ErrDirectoryURL, id: "corp", url: `ldaps://secret"b`, reason: reason},
		"an empty label":          {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://secret..example", reason: reason},
		"a hyphen at the start":   {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://-secret.example", reason: reason},
		"a hyphen at the end":     {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://secret-.example", reason: reason},
		"a Unicode host":          {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://secret\u00e9.example", reason: reason},
		"an IPv6 zone":            {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://[fe80::1%25secret]", reason: reason},
		"a long label": {
			want: session.ErrDirectoryURL, id: "corp", url: "ldaps://" + strings.Repeat("a", 64) + ".example", reason: reason,
		},
		"a long host": {
			want: session.ErrDirectoryURL, id: "corp", url: "ldaps://" + strings.Repeat("a.", 126) + "ab", reason: reason,
		},
		"no reason":      {want: dirrebind.ErrReason, id: "corp", url: good, reason: ""},
		"a blank reason": {want: dirrebind.ErrReason, id: "corp", url: good, reason: " \t"},
		"a line break": {
			want: audit.ErrInvalidReason, id: "corp", url: good, reason: "moved\nforged line",
		},
		"a long reason": {
			want: audit.ErrInvalidReason, id: "corp", url: good, reason: strings.Repeat("a", audit.MaxReasonLen+1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, err := dirrebind.New(tc.id, tc.url, "", tc.reason, rebindTime())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if err != nil {
				if strings.Contains(err.Error(), "secret") {
					t.Errorf("err = %q, want it without the URL", err)
				}

				return
			}

			if r.ID() != "corp" || !r.At().Equal(rebindTime()) {
				t.Errorf("rebind = %q %v", r.ID(), r.At())
			}
		})
	}
}

// TestDirectoryRebindAllow is the table of the records that a rebind may and
// may not replace.
func TestDirectoryRebindAllow(t *testing.T) {
	t.Parallel()

	r, err := dirrebind.New("corp", "ldaps://new.example.org", "", "moved", rebindTime())
	if err != nil {
		t.Fatalf("new rebind: %v", err)
	}

	people := func(total, directory, other int64) dirrebind.Principals {
		return dirrebind.Principals{Total: total, Directory: directory, Other: other, SignedIn: directory + other}
	}

	const ldap, oidc = "ldap:ldaps://ldap.example.org#entryUUID", "https://idp.example"

	for name, tc := range map[string]struct {
		want error
		rec  dirrebind.Record
	}{
		"a directory":        {nil, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: ldap, StoredMode: "", Principals: people(0, 0, 0)}},
		"a stored directory": {nil, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: ldap, StoredMode: session.ModeLDAP, Principals: people(1, 1, 0)}},
		"an issuer":          {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: oidc, StoredMode: "", Principals: people(1, 0, 1)}},
		"a stored directory with a lost record and an OIDC person": {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "entryUUID", Binding: "", StoredMode: session.ModeLDAP, Principals: people(1, 0, 1)}},
		"an OAuth record":                   {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: "oauth:" + ldap, StoredMode: "", Principals: people(0, 0, 0)}},
		"a directory with a stored OIDC ID": {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: ldap, StoredMode: session.ModeOIDC, Principals: people(0, 0, 0)}},
		"a lost record with a stored OIDC":  {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: "", StoredMode: session.ModeOIDC, Principals: people(1, 1, 0)}},
		"nothing":                           {session.ErrProviderNotFound, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: "", StoredMode: "", Principals: people(0, 0, 0)}},
		"a lost record with no attribute":   {dirrebind.ErrSubjectMissing, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: "", StoredMode: "", Principals: people(2, 1, 0)}},
		"a lost record of mixed people":     {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: "", StoredMode: "", Principals: people(2, 1, 1)}},
		"a lost record of local people":     {dirrebind.ErrNotDirectory, dirrebind.Record{Memberships: 0, StoredDirectory: nil, StoredSubject: "", Binding: "", StoredMode: "", Principals: people(2, 0, 0)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := r.Allow(tc.rec); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// unusedStore fails the test when the service calls it.
type unusedStore struct{ t *testing.T }

// RebindDirectory implements dirrebind.Store.
func (s unusedStore) RebindDirectory(
	context.Context, dirrebind.Rebind, audit.Entry, dirrebind.Check,
) (dirrebind.Result, error) {
	s.t.Error("the service called the store")

	return dirrebind.Result{}, errors.ErrUnsupported
}

// TestServiceRefusesBeforeTheStore proves that the service never calls the
// store with no check of the caller, or with input that New refuses.
func TestServiceRefusesBeforeTheStore(t *testing.T) {
	t.Parallel()

	svc, err := dirrebind.NewService(unusedStore{t: t}, rebindTime)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	var e audit.Entry

	in := dirrebind.Input{Subject: "", ProviderID: "corp", URL: "ldaps://new.example.org", Reason: "moved"}
	if _, err := svc.Rebind(t.Context(), e, in, nil); !errors.Is(err, session.ErrInvalidProvider) {
		t.Errorf("no check = %v, want ErrInvalidProvider", err)
	}

	allow := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	in.Reason = ""

	if _, err := svc.Rebind(t.Context(), e, in, allow); !errors.Is(err, dirrebind.ErrReason) {
		t.Errorf("no reason = %v, want ErrReason", err)
	}

	if _, err := dirrebind.NewService(unusedStore{t: t}, nil); !errors.Is(err, session.ErrMissingDependency) {
		t.Errorf("no clock = %v, want ErrMissingDependency", err)
	}

	if _, err := dirrebind.NewService(nil, rebindTime); !errors.Is(err, session.ErrMissingDependency) {
		t.Errorf("no store = %v, want ErrMissingDependency", err)
	}
}

// TestDirectoryRebindHosts proves that a rebind takes each form of a host that
// a directory can have.
func TestDirectoryRebindHosts(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"ldaps://DC1.corp.example.":                  "ldap:ldaps://dc1.corp.example#entryUUID",
		"ldaps://dc_1":                               "ldap:ldaps://dc_1#entryUUID",
		"ldap://192.0.2.7:1389":                      "ldap:ldap://192.0.2.7:1389#entryUUID",
		"ldaps://[2001:db8::1]":                      "ldap:ldaps://[2001:db8::1]#entryUUID",
		"ldaps://xn--caf-dma.example":                "ldap:ldaps://xn--caf-dma.example#entryUUID",
		"ldaps://" + strings.Repeat("a.", 126) + "a": "ldap:ldaps://" + strings.Repeat("a.", 126) + "a#entryUUID",
	} {
		r, err := dirrebind.New("corp", raw, "", "moved", rebindTime())
		if err != nil {
			t.Errorf("rebind to %q: %v", raw, err)

			continue
		}

		got, err := r.Binding(directoryRecord("ldap:ldaps://old.example#entryUUID"))
		if err != nil || got != want {
			t.Errorf("rebind to %q = %q, %v, want %q", raw, got, err, want)
		}
	}
}

// directoryRecord returns a record with the binding, one person of an LDAP
// sign-in and no stored provider.
func directoryRecord(binding string) dirrebind.Record {
	return dirrebind.Record{
		Memberships:   0,
		StoredSubject: "", StoredDirectory: nil,
		Binding: binding, StoredMode: "",
		Principals: dirrebind.Principals{Total: 1, Directory: 1, Other: 0, SignedIn: 1},
	}
}

// TestDirectoryRebindSubject proves that a rebind keeps the recorded subject
// attribute, that it needs one for a record that holds none, and that it never
// changes one: another attribute gives each person a new account.
func TestDirectoryRebindSubject(t *testing.T) {
	t.Parallel()

	const old, moved = "ldap:ldaps://old.example", "ldap:ldaps://new.example"

	for name, tc := range map[string]struct {
		want             error
		recorded         string
		subject, binding string
		written          bool
	}{
		"kept": {
			want: nil, recorded: old + "#objectGUID", subject: "", binding: moved + "#objectGUID", written: false,
		},
		"the same attribute": {
			want: nil, recorded: old + "#entryUUID", subject: "entryUUID", binding: moved + "#entryUUID", written: false,
		},
		"another attribute": {
			want: dirrebind.ErrSubjectFixed, recorded: old + "#entryUUID", subject: "objectGUID", binding: "", written: false,
		},
		"a lost record": {
			want: nil, recorded: "", subject: "objectGUID", binding: moved + "#objectGUID", written: true,
		},
		"a lost record with no attribute": {
			want: dirrebind.ErrSubjectMissing, recorded: "", subject: "", binding: "", written: false,
		},
		"a record with no attribute": {
			want: dirrebind.ErrSubjectMissing, recorded: old, subject: "", binding: "", written: false,
		},
		"a record with an unknown attribute": {
			want: dirrebind.ErrSubjectMissing, recorded: old + "#mail", subject: "", binding: "", written: false,
		},
		"a record that the request repairs": {
			want: nil, recorded: old + "#mail", subject: "entryUUID", binding: moved + "#entryUUID", written: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := rebindWith(t, tc.subject)

			rec := directoryRecord(tc.recorded)
			if err := r.Allow(rec); !errors.Is(err, tc.want) {
				t.Errorf("allow = %v, want %v", err, tc.want)
			}

			got, err := r.Binding(rec)
			if !errors.Is(err, tc.want) || got != tc.binding {
				t.Fatalf("binding = %q, %v, want %q, %v", got, err, tc.binding, tc.want)
			}

			if err != nil {
				return
			}

			if res := r.Effect(rec, 0); res.SubjectWritten != tc.written {
				t.Errorf("effect = %+v, want written %v", res, tc.written)
			}

			checkSubjectNamed(t, r, rec, got)
		})
	}
}

// rebindWith returns a rebind of corp to another directory with the subject attribute
// subject.
func rebindWith(t *testing.T, subject string) dirrebind.Rebind {
	t.Helper()

	r, err := dirrebind.New("corp", "ldaps://new.example", subject, "moved", rebindTime())
	if err != nil {
		t.Fatalf("new rebind: %v", err)
	}

	return r
}

// checkSubjectNamed checks that the effect of r on rec has the attribute of binding,
// and that the alert names the attribute only when the rebind wrote it.
func checkSubjectNamed(t *testing.T, r dirrebind.Rebind, rec dirrebind.Record, binding string) {
	t.Helper()

	res := r.Effect(rec, 0)
	if !strings.HasSuffix(binding, "#"+res.Subject) {
		t.Errorf("effect = %+v, want the attribute of %q", res, binding)
	}

	alert := r.Alert("alice", res)
	subject, named := alert.Attributes["subject-attribute"]

	if named != res.SubjectWritten ||
		strings.Contains(alert.Summary, "the subject attribute "+subject) != res.SubjectWritten {
		t.Errorf("alert = %+v, want the attribute: %t", alert, res.SubjectWritten)
	}
}

// TestDirectoryRebindRefusesAnotherAttribute sends attributes that can change
// or that are not exact names to New.
func TestDirectoryRebindRefusesAnotherAttribute(t *testing.T) {
	t.Parallel()

	for _, subject := range []string{"mail", "uid", "entryuuid", " entryUUID", "entryUUID\n", "entryUUID#objectGUID", "dn"} {
		_, err := dirrebind.New("corp", "ldaps://new.example", subject, "moved", rebindTime())
		if !errors.Is(err, session.ErrDirectorySubject) {
			t.Errorf("attribute %q = %v, want session.ErrDirectorySubject", subject, err)
		}
	}
}
