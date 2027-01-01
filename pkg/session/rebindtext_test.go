package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// TestCheckFirstBinding is the table of the first bindings that a store may and
// may not record.
func TestCheckFirstBinding(t *testing.T) {
	t.Parallel()

	const directory, issuer, oauth = "ldap:ldaps://h#entryUUID", "https://idp.example", "oauth:https://idp.example/user"

	for _, tc := range []struct {
		want          error
		name, binding string
		people        [3]int64
	}{
		{session.ErrBindingLost, "a directory with an LDAP person", directory, [3]int64{1, 1, 0}},
		{session.ErrBindingLost, "a directory with a person who signed in", directory, [3]int64{1, 0, 0}},
		{session.ErrBindingLost, "a directory with a person of another provider", directory, [3]int64{2, 1, 1}},
		{nil, "a directory with people of an administrator", directory, [3]int64{0, 0, 0}},
		{nil, "an issuer with people of an administrator", issuer, [3]int64{0, 0, 0}},
		{session.ErrProviderHasPeople, "an issuer with a person who signed in", issuer, [3]int64{1, 0, 0}},
		{session.ErrProviderHasPeople, "an issuer with LDAP people", issuer, [3]int64{2, 1, 0}},
		{session.ErrProviderHasPeople, "an OAuth provider with people of another one", oauth, [3]int64{1, 0, 1}},
	} {
		err := session.CheckFirstBinding(tc.binding, tc.people[0], tc.people[1], tc.people[2])
		if !errors.Is(err, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, err, tc.want)
		}
	}
}

// TestBindProvidersNamesABackup proves that the start error names no rebind
// when a rebind would refuse the ID.
func TestBindProvidersNamesABackup(t *testing.T) {
	t.Parallel()

	next := []session.Provider{{
		ID: "corp", Issuer: "", UserinfoURL: "",
		CASServerURL: "", CASSubjectAttribute: "", HeaderIssuer: "", HeaderKeySource: "",
		DirectoryURL: "ldaps://ldap.example.org", DirectorySubject: "entryUUID",
	}}

	for _, people := range [][3]int64{{1, 0, 0}, {2, 1, 1}} {
		store := &memoryProviders{
			err: session.CheckFirstBinding(
				"ldap:ldaps://ldap.example.org#entryUUID",
				people[0],
				people[1],
				people[2],
			),
			issuers: nil,
		}

		err := session.BindProviders(t.Context(), store, next, time.Unix(1, 0))
		if err == nil || !errors.Is(err, session.ErrBindingLost) {
			t.Fatalf("%+v: err = %v, want ErrBindingLost", people, err)
		}

		if text := err.Error(); !strings.Contains(text, "restore a backup") || strings.Contains(text, "POST ") {
			t.Errorf("%+v: err = %q, want it to name a backup and no rebind", people, text)
		}
	}
}

// TestBindProvidersNamesTheRebindProcedure proves that both start errors name
// the provider ID and the call that solves them.
func TestBindProvidersNamesTheRebindProcedure(t *testing.T) {
	t.Parallel()

	next := []session.Provider{{
		ID: "corp", Issuer: "", UserinfoURL: "",
		CASServerURL: "", CASSubjectAttribute: "", HeaderIssuer: "", HeaderKeySource: "",
		DirectoryURL: "ldaps://new.example.org", DirectorySubject: "entryUUID",
	}}

	for name, tc := range map[string]struct {
		store *memoryProviders
		want  error
	}{
		"a lost record": {
			&memoryProviders{err: session.ErrBindingLost, issuers: nil}, session.ErrBindingLost,
		},
		"another URL": {
			&memoryProviders{err: nil, issuers: map[string]string{"corp": "ldap:ldaps://ldap.example.org#entryUUID"}},
			session.ErrIssuerChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := session.BindProviders(t.Context(), tc.store, next, time.Unix(1, 0))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			for _, text := range []string{
				`"corp"`, "without the LDAP flags", "POST /api/server/sign-in-providers/corp/rebind",
			} {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("err = %q, want it to hold %q", err, text)
				}
			}
		})
	}
}

// TestBindProvidersRefusesAnotherSubject proves that a start with another
// subject attribute stops with both values, and that an attribute that can
// change never gets into the record.
func TestBindProvidersRefusesAnotherSubject(t *testing.T) {
	t.Parallel()

	provider := func(subject string) []session.Provider {
		return []session.Provider{
			{
				ID:                  "corp",
				Issuer:              "",
				UserinfoURL:         "",
				CASServerURL:        "",
				CASSubjectAttribute: "",
				HeaderIssuer:        "",
				HeaderKeySource:     "",
				DirectoryURL:        "ldaps://ldap.example.org",
				DirectorySubject:    subject,
			},
		}
	}

	for _, subject := range []string{"", "mail", "entryuuid", "entryUUID ", "entryUUID#objectGUID"} {
		store := &memoryProviders{err: nil, issuers: map[string]string{}}

		err := session.BindProviders(t.Context(), store, provider(subject), time.Unix(1, 0))
		if !errors.Is(err, session.ErrDirectorySubject) || len(store.issuers) != 0 {
			t.Errorf(
				"attribute %q = %v with %d records, want ErrDirectorySubject and none",
				subject,
				err,
				len(store.issuers),
			)
		}
	}

	store := &memoryProviders{err: nil, issuers: map[string]string{}}
	if err := session.BindProviders(t.Context(), store, provider("entryUUID"), time.Unix(1, 0)); err != nil {
		t.Fatalf("first start: %v", err)
	}

	err := session.BindProviders(t.Context(), store, provider("objectGUID"), time.Unix(2, 0))
	if err == nil || !errors.Is(err, session.ErrIssuerChanged) ||
		!strings.Contains(err.Error(), `"entryUUID" in the database`) ||
		!strings.Contains(err.Error(), `"objectGUID" in the configuration`) {
		t.Fatalf("start with another attribute = %v, want ErrIssuerChanged with both values", err)
	}
}

// TestDirectoryBinding proves that the binding of a directory has only a valid
// URL and an attribute on the list, as if no caller checked them.
func TestDirectoryBinding(t *testing.T) {
	t.Parallel()

	got, err := session.DirectoryBinding("LDAPS://ldap.example.org:636", "objectGUID")
	if err != nil || got != "ldap:ldaps://ldap.example.org#objectGUID" {
		t.Errorf("binding = %q, %v, want the normalized URL and the attribute", got, err)
	}

	for _, subject := range []string{"", "mail", "ENTRYUUID", "entryUUID#objectGUID"} {
		if got, err := session.DirectoryBinding("ldaps://h", subject); !errors.Is(err, session.ErrDirectorySubject) {
			t.Errorf("binding with %q = %q, %v, want ErrDirectorySubject", subject, got, err)
		}
	}

	if got, err := session.DirectoryBinding("https://h", "entryUUID"); !errors.Is(err, session.ErrDirectoryURL) {
		t.Errorf("binding of another scheme = %q, %v, want ErrDirectoryURL", got, err)
	}
}

// TestStartNamesTheRebindForARecordWithNoSubject proves that the refusal of a
// record with no valid subject attribute shows the URL and names the rebind with
// the attribute, and that it never shows the bad part of the record.
func TestStartNamesTheRebindForARecordWithNoSubject(t *testing.T) {
	t.Parallel()

	for _, mark := range []string{"", "#", "#mail", "#entryUUID#objectGUID"} {
		store := &memoryProviders{err: nil, issuers: map[string]string{"corp": "ldap:ldaps://ldap.example.org" + mark}}

		err := session.BindProviders(t.Context(), store, []session.Provider{
			{
				ID:                  "corp",
				Issuer:              "",
				UserinfoURL:         "",
				CASServerURL:        "",
				CASSubjectAttribute: "",
				HeaderIssuer:        "",
				HeaderKeySource:     "",
				DirectoryURL:        "ldaps://ldap.example.org",
				DirectorySubject:    "entryUUID",
			},
		}, time.Unix(1, 0))
		if err == nil || !errors.Is(err, session.ErrIssuerChanged) {
			t.Errorf("record %q: %v, want ErrIssuerChanged", mark, err)

			continue
		}

		text := err.Error()
		if !strings.Contains(text, `"ldaps://ldap.example.org"`) || !strings.Contains(text, "/corp/rebind") ||
			!strings.Contains(
				text,
				`"subject"`,
			) || strings.Contains(text, "mail") || strings.Contains(text, "back to") {
			t.Errorf("record %q: %q, want the URL and the rebind with the subject", mark, text)
		}
	}
}

// TestStartRefusesARecordOfAnotherKind proves that the refusal of an LDAP provider
// whose ID has the record of another kind of provider names a new ID, does not
// name the rebind that refuses such an ID, and does not show the record.
func TestStartRefusesARecordOfAnotherKind(t *testing.T) {
	t.Parallel()

	for _, record := range []string{"https://idp.example", "https://idp.example/user#sub"} {
		store := &memoryProviders{err: nil, issuers: map[string]string{"corp": record}}

		err := session.BindProviders(t.Context(), store, []session.Provider{
			{
				ID:                  "corp",
				Issuer:              "",
				UserinfoURL:         "",
				CASServerURL:        "",
				CASSubjectAttribute: "",
				HeaderIssuer:        "",
				HeaderKeySource:     "",
				DirectoryURL:        "ldaps://ldap.example.org",
				DirectorySubject:    "entryUUID",
			},
		}, time.Unix(1, 0))
		if err == nil || !errors.Is(err, session.ErrIssuerChanged) {
			t.Errorf("record %q: %v, want ErrIssuerChanged", record, err)

			continue
		}

		text := err.Error()
		if !strings.Contains(text, "--ldap-provider") || strings.Contains(text, "rebind") ||
			strings.Contains(text, "idp.example") {
			t.Errorf("record %q: %q, want a new provider ID, no rebind and no record", record, text)
		}
	}
}
