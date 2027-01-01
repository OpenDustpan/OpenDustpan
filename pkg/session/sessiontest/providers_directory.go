package sessiontest

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/pkg/session"
)

// NewDirectoryConfig returns a valid stored provider id in the LDAP mode at the
// directory URL url, with a value in each field, made and changed at minute 5.
func NewDirectoryConfig(id, url string) session.ProviderConfig {
	p := newProviderConfig(id)
	p.Mode, p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = session.ModeLDAP, "", "", []byte{}, []string{}
	p.Directory = directoryWith(url, "(sAMAccountName={user})")

	return p
}

// directoryWith returns the document of settings with a value in each field.
func directoryWith(url, filter string) json.RawMessage {
	return json.RawMessage(`{"url":` + strconv.Quote(url) + `,"subject":"objectGUID",` +
		`"bindDn":"cn=dustpan,dc=example,dc=org","bindPasswordRef":"env:BIND","baseDn":"ou=people,dc=example,dc=org",` +
		`"userFilter":` + strconv.Quote(filter) + `,"userNameAttribute":"sAMAccountName","emailAttribute":"mail",` +
		`"nameAttribute":"displayName","caBundle":"certificates of the directory",` +
		`"disabledAttribute":"userAccountControl","groups":"search","groupBaseDn":"ou=groups,dc=example,dc=org",` +
		`"groupFilter":"(objectClass=group)","groupMemberAttribute":"member","groupMemberOfAttribute":"memberOf",` +
		`"groupNameAttribute":"cn","disabledValues":["a b","c"],"disabledMask":18446744073709551615,` +
		`"subjectFailureLimit":7,"startTLS":true}`)
}

// testProviderDirectoryRoundTrip proves that an LDAP provider keeps each setting
// through a create, an update and a list, and that an update never changes its
// directory URL.
func testProviderDirectoryRoundTrip(t *testing.T, s Store) {
	t.Helper()

	corp := NewDirectoryConfig("corp", "ldaps://dir.example.org")
	mustCreateProvider(t, s, corp)

	got, err := s.GetProviderConfig(t.Context(), "corp")
	if err != nil {
		t.Fatalf("get provider: %v", err)
	}

	equalProviderConfig(t, got, corp)

	changed := NewDirectoryConfig("corp", "ldaps://other.example.org")
	changed.Version, changed.UpdatedAt = 2, at(6)
	changed.Directory = directoryWith("ldaps://other.example.org", "(uid={user})")

	wantErr(
		t,
		"update with another directory URL",
		s.UpdateProviderConfig(
			t.Context(),
			changed,
			providerEntry("corp", at(6)),
			nil,
			allowReach,
		),
		session.ErrIssuerChanged,
	)

	changed.Directory = directoryWith("ldaps://dir.example.org", "(uid={user})")

	err = s.UpdateProviderConfig(t.Context(), changed, providerEntry("corp", at(6)), nil, allowReach)
	if err != nil {
		t.Fatalf("update: %v", err)
	}

	list, err := s.ListProviderConfigs(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v; want corp", list, err)
	}

	equalProviderConfig(t, list[0], changed)
}

// testProviderDirectoryUnique proves that a create with the directory URL of
// another provider is session.ErrDirectoryInUse, and that providers of other
// modes, which have no such URL, do not count.
func testProviderDirectoryUnique(t *testing.T, s Store) {
	t.Helper()

	const url = "ldaps://dir.example.org"

	mustCreateProvider(t, s, newProviderConfig("one"))
	mustCreateProvider(t, s, newProviderConfig("two"))
	mustCreateProvider(t, s, NewDirectoryConfig("corp", url))

	second := NewDirectoryConfig("second", url)
	if err := s.CreateProviderConfig(t.Context(), second, providerEntry("second", at(5)), allowReach); !errors.Is(
		err, session.ErrDirectoryInUse,
	) {
		t.Errorf("create with the URL of another provider = %v, want ErrDirectoryInUse", err)
	}

	same := NewDirectoryConfig("corp", url)
	if err := s.CreateProviderConfig(t.Context(), same, providerEntry("corp", at(5)), allowReach); !errors.Is(
		err, session.ErrProviderExists,
	) {
		t.Errorf("create with a used ID = %v, want ErrProviderExists", err)
	}

	if _, err := s.GetProviderConfig(t.Context(), "second"); !errors.Is(err, session.ErrProviderNotFound) {
		t.Errorf("get after a refused create = %v, want ErrProviderNotFound", err)
	}

	mustHaveNoRecord(t, s, "second")
}

// mustHaveNoRecord proves that the provider ID id has no binding: a refused create
// left none. It writes a binding, so call it at the end of a case.
func mustHaveNoRecord(t *testing.T, s Store, id string) {
	t.Helper()

	const probe = "ldap:ldaps://probe.example.org#entryUUID"

	if got, err := s.BindProvider(t.Context(), id, probe, at(9)); err != nil || got != probe {
		t.Errorf("binding of %s after a refused create = %q, %v; want none before this call", id, got, err)
	}
}

// testProviderDirectoryRace starts several creates with one directory URL
// together. One wins and each other is session.ErrDirectoryInUse.
func testProviderDirectoryRace(t *testing.T, s Store) {
	t.Helper()

	ids := []string{"aa", "bb", "cc", "dd"}
	errs := make([]error, len(ids))

	var wg sync.WaitGroup

	for i, id := range ids {
		wg.Go(func() {
			errs[i] = s.CreateProviderConfig(
				t.Context(), NewDirectoryConfig(id, "ldaps://dir.example.org"), providerEntry(id, at(5)), allowReach,
			)
		})
	}

	wg.Wait()

	won := 0

	for i, err := range errs {
		if err == nil {
			won++

			continue
		}

		mustHaveNoRecord(t, s, ids[i])

		if !errors.Is(err, session.ErrDirectoryInUse) {
			t.Errorf("create %s = %v, want ErrDirectoryInUse", ids[i], err)
		}
	}

	if list, err := s.ListProviderConfigs(t.Context()); err != nil || won != 1 || len(list) != 1 {
		t.Errorf("%d creates won and the store has %d providers, %v; want 1 and 1", won, len(list), err)
	}
}

// testProviderSessionNeedsTheReadDirectory keeps the version fixed so that
// the comparison of the binding alone can refuse the write.
func testProviderSessionNeedsTheReadDirectory(t *testing.T, s Store) {
	t.Helper()
	ctx := t.Context()
	corp := NewDirectoryConfig("corp", "ldaps://dir.example.org")
	mustCreateProvider(t, s, corp)
	mustSubjectPrincipal(t, s, "prn-alice", "corp:alice")
	changed := corp.Used()
	changed.Directory = bytes.Replace(changed.Directory, []byte("objectGUID"), []byte("entryUUID"), 1)
	sess := newSession("ses-late", "prn-alice", at(8))
	sess.Provider = corp.ID
	other := NewDirectoryConfig(corp.ID, "ldaps://other.example.org")
	for name, used := range map[string]*session.ProviderConfig{"URL": other.Used(), "subject": changed} {
		wantErr(t, "check another "+name, s.CheckStoredProvider(ctx, used), session.ErrIssuerChanged)
		_, err := s.CreateProviderSession(ctx, sess, used, digest(2), entry(sess.ID, at(8)))
		wantErr(t, "write with another "+name, err, session.ErrIssuerChanged)
	}
	wantErr(t, "check the directory", s.CheckStoredProvider(ctx, corp.Used()), nil)
	_, err := s.CreateProviderSession(ctx, sess, corp.Used(), digest(2), entry(sess.ID, at(8)))
	wantErr(t, "write with the directory", err, nil)
}
