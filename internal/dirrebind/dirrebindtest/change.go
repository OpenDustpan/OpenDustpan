package dirrebindtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/internal/signinsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// newStored returns the version of the stored LDAP provider rebindID.
func newStored(version int64) session.ProviderConfig {
	return newStoredAt(version, "ldaps://ldap.example.org")
}

// newStoredAt returns newStored at the directory URL url. Its subject attribute
// is the one of oldDirectory, so it agrees with the record of boundPerson.
func newStoredAt(version int64, url string) session.ProviderConfig {
	p := sessiontest.NewDirectoryConfig(rebindID, url)
	p.Directory = bytes.Replace(p.Directory, []byte(`"objectGUID"`), []byte(`"entryUUID"`), 1)
	p.Version, p.CreatedAt, p.UpdatedAt = version, at(0), at(int(version))

	return p
}

// changeEntry returns the entry of a change of the stored provider.
func changeEntry(version int64) audit.Entry {
	e := entry(session.ProviderRef(rebindID), at(int(version)))
	e.Changes = []audit.Change{{Key: "userFilter", Old: nil, New: "a-secret-looking-value", Layer: "", TakesEffect: ""}}

	return e
}

// createStored stores the first version of p.
func createStored(t *testing.T, h Harness, p session.ProviderConfig) {
	t.Helper()

	if err := h.Configs.CreateProviderConfig(t.Context(), p, changeEntry(1), allowRebind); err != nil {
		t.Fatalf("create the provider: %v", err)
	}
}

// wantChange checks that the outbox holds count alerts, and that the last one
// tells the administrators that alice did change, with no value of a setting.
func wantChange(t *testing.T, h Harness, count int, change string) {
	t.Helper()

	all := storedAlerts(t, h)
	if len(all) != count {
		t.Fatalf("alerts after %q = %d, want %d", change, len(all), count)
	}

	n := all[count-1]
	if n.Type != notify.SignInProviderChanged || n.Severity != notify.SeverityCritical ||
		len(n.Recipients) != 1 || !n.Recipients[0].Admins || n.Attributes["caller"] != "alice" ||
		n.Attributes["provider"] != rebindID || n.Attributes["change"] != change ||
		n.Attributes["settings"] != "userFilter" {
		t.Errorf("alert = %+v, want a critical one for the administrators with the caller, the ID and %q", n, change)
	}
}

// testChangeAlerts proves that a create, a change, a disable and a delete each
// write one alert.
func testChangeAlerts(t *testing.T, h Harness) {
	t.Helper()

	createStored(t, h, newStored(1))
	wantChange(t, h, 1, "created")

	if err := h.Configs.UpdateProviderConfig(t.Context(), newStored(2), changeEntry(2), nil, allowRebind); err != nil {
		t.Fatalf("change the provider: %v", err)
	}

	wantChange(t, h, 2, "changed")

	if _, err := h.Configs.DisableProviderConfig(t.Context(), newStored(3), changeEntry(3), nil); err != nil {
		t.Fatalf("disable the provider: %v", err)
	}

	wantChange(t, h, 3, "disabled")

	if err := h.Configs.DeleteProviderConfig(t.Context(), rebindID, changeEntry(4), nil); err != nil {
		t.Fatalf("delete the provider: %v", err)
	}

	wantChange(t, h, 4, "deleted")
}

// testChangeRefused proves that a change that the store refuses writes no
// alert.
func testChangeRefused(t *testing.T, h Harness) {
	t.Helper()

	createStored(t, h, newStored(1))
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)

	ctx := t.Context()

	wantErr(t, "a second create", h.Configs.CreateProviderConfig(ctx, newStored(1), changeEntry(1), allowRebind),
		session.ErrProviderExists)
	wantErr(t, "a stale change", h.Configs.UpdateProviderConfig(ctx, newStored(5), changeEntry(5), nil, allowRebind),
		session.ErrProviderChanged)
	_, disableErr := h.Configs.DisableProviderConfig(ctx, newStored(5), changeEntry(5), nil)
	wantErr(t, "a stale disable", disableErr,
		session.ErrProviderChanged)
	wantErr(t, "a delete with people", h.Configs.DeleteProviderConfig(ctx, rebindID, changeEntry(5), nil),
		session.ErrProviderInUse)
	wantErr(t, "a delete of an unknown ID", h.Configs.DeleteProviderConfig(ctx, "none", changeEntry(5), nil),
		session.ErrProviderNotFound)
	wantChange(t, h, 1, "created")
}

// testChangeOtherKind proves that a provider of another mode writes no alert.
func testChangeOtherKind(t *testing.T, h Harness) {
	t.Helper()

	p := newStored(1)
	p.Mode, p.Issuer, p.ClientID, p.SealedSecret = session.ModeOIDC, "https://idp.example", "dustpan", []byte("sealed")
	p.Directory = nil

	createStored(t, h, p)

	p.Version = 2
	if _, err := h.Configs.DisableProviderConfig(t.Context(), p, changeEntry(2), nil); err != nil {
		t.Fatalf("disable the provider: %v", err)
	}

	if err := h.Configs.DeleteProviderConfig(t.Context(), rebindID, changeEntry(3), nil); err != nil {
		t.Fatalf("delete the provider: %v", err)
	}

	if got := storedAlerts(t, h); len(got) != 0 {
		t.Errorf("alerts = %+v, want none", got)
	}
}

// testChangeMaintenance proves that a disable, which works in maintenance mode,
// writes its alert there too.
func testChangeMaintenance(t *testing.T, h Harness) {
	t.Helper()

	createStored(t, h, newStored(1))

	if err := h.State.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	if _, err := h.Configs.DisableProviderConfig(t.Context(), newStored(2), changeEntry(2), nil); err != nil {
		t.Fatalf("disable the provider in maintenance mode: %v", err)
	}

	wantChange(t, h, 2, "disabled")
}

// testRebindStored proves that a rebind gives a stored LDAP provider the new
// directory URL, and keeps its other settings.
func testRebindStored(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	createStored(t, h, newStored(1))

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	if err != nil {
		t.Fatalf("rebind: %v", err)
	}

	got, err := h.Configs.GetProviderConfig(t.Context(), rebindID)
	if err != nil {
		t.Fatalf("get the provider: %v", err)
	}

	want := newStoredAt(1, newURL)
	if !bytes.Equal(got.Directory, want.Directory) {
		t.Errorf("settings = %s, want %s", got.Directory, want.Directory)
	}
}

// testRebindStoredTaken proves that a rebind cannot give a stored provider the
// directory of another one, and then changes nothing.
func testRebindStoredTaken(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	createStored(t, h, newStored(1))

	other := sessiontest.NewDirectoryConfig("other", newURL)
	if err := h.Configs.CreateProviderConfig(t.Context(), other, changeEntry(1), allowRebind); err != nil {
		t.Fatalf("create the other provider: %v", err)
	}

	before := len(storedAlerts(t, h))

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "a rebind to the URL of another provider", err, session.ErrDirectoryInUse)

	got, err := h.Configs.GetProviderConfig(t.Context(), rebindID)
	if err != nil || !bytes.Equal(got.Directory, newStored(1).Directory) {
		t.Errorf("provider = %s, %v; want the old settings", got.Directory, err)
	}

	if after := len(storedAlerts(t, h)); after != before {
		t.Errorf("alerts = %d, want %d", after, before)
	}
}

// testRebindStaticTaken proves the refusal for a provider with no stored row,
// where the unique index of the stored directories cannot help.
func testRebindStaticTaken(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)

	other := sessiontest.NewDirectoryConfig("other", newURL)
	if err := h.Configs.CreateProviderConfig(t.Context(), other, changeEntry(1), allowRebind); err != nil {
		t.Fatalf("create the other provider: %v", err)
	}

	_, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind)
	wantErr(t, "a rebind to the URL of a stored provider", err, session.ErrDirectoryInUse)
}

// wantTaken checks that err refuses a used directory and names both provider IDs.
func wantTaken(t *testing.T, what string, err error, id, other string) {
	t.Helper()
	wantErr(t, what, err, session.ErrDirectoryInUse)

	if err == nil {
		t.Fatalf("%s: got no error, want ErrDirectoryInUse", what)
	}

	if text := err.Error(); !strings.Contains(text, " "+id+" ") || !strings.Contains(text, " "+other+" ") {
		t.Errorf("%s: %q, want both IDs %s and %s", what, text, id, other)
	}
}

// testBindStoredTaken proves that a provider of the configuration gets no record
// of the directory of a stored provider, and that its record from before does not
// help it.
func testBindStoredTaken(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()

	mustBind(t, h.Store, "early", oldDirectory)
	createStored(t, h, newStored(1))

	_, err := h.Store.BindProvider(ctx, "late", oldDirectory, at(2))
	wantTaken(t, "a first record", err, "late", rebindID)

	// Another subject attribute is the same directory.
	_, err = h.Store.BindProvider(ctx, "late", "ldap:ldaps://ldap.example.org#objectGUID", at(2))
	wantTaken(t, "a first record with another attribute", err, "late", rebindID)

	_, err = h.Store.BindProvider(ctx, "early", oldDirectory, at(2))
	wantTaken(t, "a record from before", err, "early", rebindID)

	// The refused calls wrote no record, and another directory is free.
	mustBind(t, h.Store, "late", newDirectory)
	mustBind(t, h.Store, rebindID, oldDirectory)
}

// testRecordTaken proves that a create and a rebind of a stored provider cannot
// take the directory of another ID that has people and no stored provider. The
// record of an ID with no people does not count.
func testRecordTaken(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()

	mustBind(t, h.Store, "static", newDirectory)
	mustSubject(t, h.Store, "prn-1", "static:one", principal.SourceLDAP)
	mustBind(t, h.Store, "empty", oldDirectory)

	p := newStoredAt(1, newURL)
	wantTaken(t, "a create", h.Configs.CreateProviderConfig(ctx, p, changeEntry(1), allowRebind), rebindID, "static")

	// A record with no subject attribute is the same directory.
	h.Exec(t, `UPDATE oidc_providers SET issuer = 'ldap:`+newURL+`' WHERE provider_id = 'static'`)
	wantTaken(t, "a create at a record with no attribute",
		h.Configs.CreateProviderConfig(ctx, p, changeEntry(1), allowRebind),
		rebindID, "static")

	createStored(t, h, newStored(1))

	_, err := h.Rebinder.RebindDirectory(ctx, newRebind(t), rebindEntry(), allowRebind)
	wantTaken(t, "a rebind", err, rebindID, "static")

	if got := recordOf(t, h.Store, rebindID); got != oldDirectory {
		t.Errorf("record = %q, want %q", got, oldDirectory)
	}
}

// wantNoSession checks that a sign-in that read used is refused with want before
// it reaches a person and in the write of its session, and leaves no session.
func wantNoSession(t *testing.T, h Harness, used *session.ProviderConfig, want error) {
	t.Helper()

	ctx := t.Context()
	wantErr(t, "the check of the sign-in", h.Store.CheckStoredProvider(ctx, used), want)

	ss := session.Session{
		CreatedAt:    at(31),
		LastSeenAt:   at(31),
		AuthTime:     at(31),
		EndedAt:      time.Time{},
		ID:           "ses-late",
		PrincipalID:  "prn-1",
		Provider:     rebindID,
		EndReason:    "",
		SourceIP:     "",
		UserAgent:    "",
		Generation:   1,
		SignInReason: "",
	}
	_, err := h.Store.CreateProviderSession(ctx, ss, used, sha256.Sum256([]byte("late")),
		entry(session.FullRef("prn-1", ss.ID), at(31)))
	wantErr(t, "the write of the session", err, want)

	if _, err := h.Store.GetSession(ctx, ss.ID); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("read of the refused session = %v, want ErrNotFound", err)
	}
}

// testStoredSessionRebind proves that a sign-in through the old directory gets no
// session after a rebind.
func testStoredSessionRebind(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	createStored(t, h, newStored(1))

	old := newStored(1).Used()
	wantErr(t, "the check before the rebind", h.Store.CheckStoredProvider(t.Context(), old), nil)

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	wantNoSession(t, h, old, session.ErrProviderChanged)
	wantErr(t, "the check after the rebind",
		h.Store.CheckStoredProvider(t.Context(), newStoredAt(2, newURL).Used()), nil)
}

// testStoredSessionRecord proves that a stored provider signs nobody in with a
// record of another directory, of another attribute or of another kind, or with no
// record.
func testStoredSessionRecord(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	createStored(t, h, newStored(1))

	for _, record := range []string{newDirectory, "ldap:ldaps://ldap.example.org#objectGUID", "https://idp.example"} {
		h.Exec(t, `UPDATE oidc_providers SET issuer = '`+record+`' WHERE provider_id = '`+rebindID+`'`)
		wantNoSession(t, h, newStored(1).Used(), session.ErrIssuerChanged)
	}

	h.Exec(t, `DELETE FROM oidc_providers WHERE provider_id = '`+rebindID+`'`)
	wantNoSession(t, h, newStored(1).Used(), session.ErrBindingLost)
}

// testRebindStoredLost proves that a rebind of a stored provider whose record is
// lost takes the subject attribute of the stored row, and refuses another one.
func testRebindStoredLost(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	createStored(t, h, newStored(1))
	h.Exec(t, `DELETE FROM oidc_providers WHERE provider_id = '`+rebindID+`'`)

	ctx := t.Context()

	_, err := h.Rebinder.RebindDirectory(ctx, newRebindWith(t, "objectGUID"), rebindEntry(), allowRebind)
	wantErr(t, "a rebind with another attribute", err, dirrebind.ErrSubjectFixed)

	res, err := h.Rebinder.RebindDirectory(ctx, newRebind(t), rebindEntry(), allowRebind)
	if err != nil || res.Subject != "entryUUID" || !res.SubjectWritten {
		t.Fatalf("rebind = %+v, %v; want the attribute of the stored provider", res, err)
	}

	if got := recordOf(t, h.Store, rebindID); got != newDirectory {
		t.Errorf("record = %q, want %q", got, newDirectory)
	}
}

// testRebindStoredDiffers proves that a rebind does not change a record that names
// another subject attribute than the stored provider.
func testRebindStoredDiffers(t *testing.T, h Harness) {
	t.Helper()
	createStored(t, h, newStored(1))

	const other = "ldap:ldaps://ldap.example.org#objectGUID"

	h.Exec(t, `UPDATE oidc_providers SET issuer = '`+other+`' WHERE provider_id = '`+rebindID+`'`)

	for _, subject := range []string{"", "entryUUID", "objectGUID"} {
		_, err := h.Rebinder.RebindDirectory(t.Context(), newRebindWith(t, subject), rebindEntry(), allowRebind)
		wantErr(t, "a rebind with the attribute "+subject, err, dirrebind.ErrSubjectFixed)
	}

	if got := recordOf(t, h.Store, rebindID); got != other {
		t.Errorf("record = %q, want %q", got, other)
	}
}

// damage replaces the settings of the stored provider rebindID.
func damage(t *testing.T, h Harness, settings string) {
	t.Helper()
	h.Exec(t, `UPDATE sign_in_providers SET directory_settings = '`+settings+`' WHERE provider_id = '`+rebindID+`'`)
}

// createOther stores the enabled LDAP provider other at another directory.
func createOther(t *testing.T, h Harness) session.ProviderConfig {
	t.Helper()

	p := sessiontest.NewDirectoryConfig("other", "ldaps://other.example.org")

	e := changeEntry(1)
	e.Object = session.ProviderRef(p.ID)

	if err := h.Configs.CreateProviderConfig(t.Context(), p, e, allowRebind); err != nil {
		t.Fatalf("create the other provider: %v", err)
	}

	return p
}

// testDamagedSettings proves that settings that the store cannot read show their
// provider with no settings and leave the others, that the provider signs nobody
// in, that a rebind is refused, and that a disable and a delete work.
func testDamagedSettings(t *testing.T, h Harness) {
	t.Helper()

	ctx := t.Context()

	createStored(t, h, newStored(1))
	createOther(t, h)

	for _, settings := range []string{`{`, `null`, `{"newField":1}`, `{"url":"ldaps://evil.example.org"}`} {
		damage(t, h, settings)

		p, err := h.Configs.GetProviderConfig(ctx, rebindID)
		if err != nil || !p.SettingsRefused() || p.Directory != nil || !p.Enabled {
			t.Errorf("provider with the settings %s = %+v, %v; want it with no settings", settings, p, err)
		}

		if h.Store.CheckStoredProvider(ctx, p.Used()) == nil {
			t.Errorf("the check of a provider with the settings %s = nil, want a refusal", settings)
		}

		_, err = h.Rebinder.RebindDirectory(ctx, newRebind(t), rebindEntry(), allowRebind)
		wantErr(t, "a rebind with the settings "+settings, err, session.ErrInvalidProvider)

		wantFirstDamaged(t, h)
	}

	if _, err := h.Configs.DisableProviderConfig(ctx, newStored(2), changeEntry(2), nil); err != nil {
		t.Fatalf("disable the provider: %v", err)
	}

	if err := h.Configs.DeleteProviderConfig(ctx, rebindID, changeEntry(3), nil); err != nil {
		t.Fatalf("delete the provider: %v", err)
	}
}

// wantFirstDamaged checks that the list has two providers, and that only the first
// has no settings.
func wantFirstDamaged(t *testing.T, h Harness) {
	t.Helper()

	list, err := h.Configs.ListProviderConfigs(t.Context())
	if err != nil || len(list) != 2 || !list[0].SettingsRefused() || list[1].SettingsRefused() {
		t.Fatalf("list = %+v, %v; want two providers, and only the first with no settings", list, err)
	}
}

// testDamagedPath proves that a provider with settings that the store cannot read
// does not count as a sign-in path: with the password sign-in off, the last good
// provider stays enabled. The disable of the damaged one works next to it.
func testDamagedPath(t *testing.T, h Harness) {
	t.Helper()

	off := "false"
	path := signinpath.New(false, &off)

	createStored(t, h, newStored(1))
	other := createOther(t, h)
	damage(t, h, `{`)

	other.Version, other.UpdatedAt = 2, at(6)

	e := changeEntry(2)
	e.Object = session.ProviderRef(other.ID)

	_, err := h.Configs.DisableProviderConfig(t.Context(), other, e, path)
	wantErr(t, "a disable of the last good provider", err, localuser.ErrNoSignInPath)

	if _, err := h.Configs.DisableProviderConfig(t.Context(), newStored(2), changeEntry(2), path); err != nil {
		t.Fatalf("disable the damaged provider: %v", err)
	}
}

// NoProtectedGroups reports that no group is protected.
func NoProtectedGroups(ctx context.Context, _ principal.GroupReads, ids []string) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read the protected groups: %w", err)
	}

	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = false
	}

	return out, nil
}

// CoverAll gives a cover check that allows each add.
func CoverAll(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(context.Context, principal.GroupReads) error { return nil }
}

// oldMapper maps the value old to the group grp-old. With none, it has no mapping.
type oldMapper struct{ none bool }

func (m oldMapper) MapGroups(
	context.Context, string, principal.MembershipSource, string, []string,
) (map[string][]string, error) {
	if m.none {
		return nil, principal.ErrNoGroupMapping
	}

	return map[string][]string{"old": {"grp-old"}}, nil
}

// testGroupsAfterRebind proves that a sign-in that read the provider before a rebind
// adds no membership after it, also when the source has no mapping, and that a
// sign-in through the new directory does.
func testGroupsAfterRebind(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	createStored(t, h, newStored(1))
	h.Exec(t, `INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
		VALUES ('grp-old', 'grp-old', 'grp-old', 1, 1)`)

	if _, err := h.Rebinder.RebindDirectory(t.Context(), newRebind(t), rebindEntry(), allowRebind); err != nil {
		t.Fatalf("rebind: %v", err)
	}

	apply := func(used *session.ProviderConfig, m principal.GroupMapper) (principal.GroupClaimResult, error) {
		return h.Groups(m).ApplyGroupClaims(t.Context(), entry(principal.Ref("prn-1"), at(31)), principal.GroupClaims{
			PrincipalID: "prn-1", Source: principal.MembershipSourceLDAP, SourceID: rebindID, Groups: []string{"old"},
			SourceCheck: signinsvc.StoredCheck(used), Present: true,
		})
	}

	for _, none := range []bool{false, true} {
		_, err := apply(newStored(1).Used(), oldMapper{none: none})
		wantErr(t, "the groups of the old directory", err, session.ErrProviderChanged)
	}

	// The group is in Added, so the refused calls left no membership.
	res, err := apply(newStoredAt(2, newURL).Used(), oldMapper{none: false})
	if err != nil || !slices.Equal(res.Added, []string{"grp-old"}) {
		t.Errorf("the groups of the new directory = %+v, %v; want one add", res, err)
	}
}

// changeOf returns the second version of the stored provider with the setting key,
// whose document has the text old, set to the JSON text v.
func changeOf(t *testing.T, key, old, v string) session.ProviderConfig {
	t.Helper()

	p := newStored(2)
	from, to := []byte(`"`+key+`":`+old), []byte(`"`+key+`":`+v)

	if !bytes.Contains(p.Directory, from) {
		t.Fatalf("the settings have no %s", from)
	}

	p.Directory = bytes.Replace(p.Directory, from, to, 1)

	return p
}

// wantVersion checks the version of the stored provider.
func wantVersion(t *testing.T, h Harness, want int64) {
	t.Helper()

	got, err := h.Configs.GetProviderConfig(t.Context(), rebindID)
	if err != nil {
		t.Fatalf("read the provider: %v", err)
	}

	if got.Version != want {
		t.Errorf("version = %d, want %d", got.Version, want)
	}
}

// testChangeNeedsReach proves, for each setting that decides who can answer as the
// directory, which entry a user name matches or which groups a sign-in gives, that the
// store runs the check of the caller in the change with each holder of the reach, that a
// refusal changes nothing, and that no check is a refusal.
func testChangeNeedsReach(t *testing.T, h Harness) {
	t.Helper()
	createStored(t, h, newStored(1))
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-2", rebindID+":two", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-other", "corp:one", principal.SourceLDAP)
	seedHolders(t, h)

	before := len(serverEntries(t, h))

	for _, tc := range []struct{ key, old, v string }{
		{"caBundle", `"certificates of the directory"`, `"certificates of another party"`},
		{"caBundle", `"certificates of the directory"`, `""`},
		{"startTLS", `true`, `false`},
		{"userFilter", `"(sAMAccountName={user})"`, `"(|(uid={user})(cn=admin))"`},
		{"baseDn", `"ou=people,dc=example,dc=org"`, `"dc=example,dc=org"`},
		{"disabledAttribute", `"userAccountControl"`, `""`},
		{"disabledValues", `["a b","c"]`, `[]`},
		{"disabledMask", `18446744073709551615`, `0`},
		{"bindDn", `"cn=dustpan,dc=example,dc=org"`, `"cn=other,dc=example,dc=org"`},
		{"bindPasswordRef", `"env:BIND"`, `"env:OTHER"`},
		{"subjectFailureLimit", `7`, `100`},
		{"groups", `"search"`, `"off"`},
		{"groupBaseDn", `"ou=groups,dc=example,dc=org"`, `"ou=all,dc=example,dc=org"`},
		{"groupFilter", `"(objectClass=group)"`, `"(cn=*)"`},
		{"groupMemberAttribute", `"member"`, `"description"`},
		{"groupMemberOfAttribute", `"memberOf"`, `"description"`},
		{"groupNameAttribute", `"cn"`, `"description"`},
	} {
		p := changeOf(t, tc.key, tc.old, tc.v)
		calls := 0

		refuse := func(_ context.Context, r principal.GroupReads, principals, groups []string) error {
			calls++

			if r == nil || !slices.Equal(principals, []string{"prn-2"}) ||
				!slices.Equal(groups, []string{"grp-active", "grp-mapped", "grp-suspended"}) {
				t.Errorf("%s: the check got %v, %q and %q", tc.key, r, principals, groups)
			}

			return errRefused
		}

		wantErr(t, tc.key, h.Configs.UpdateProviderConfig(t.Context(), p, changeEntry(2), nil, refuse), errRefused)
		wantErr(t, tc.key+" with no check",
			h.Configs.UpdateProviderConfig(t.Context(), p, changeEntry(2), nil, nil), identity.ErrDenied)

		if calls != 1 {
			t.Errorf("%s: %d checks, want 1", tc.key, calls)
		}

		wantVersion(t, h, 1)
	}

	if after := len(serverEntries(t, h)); after != before {
		t.Errorf("entries = %d, want %d: a refused change writes none in the store", after, before)
	}

	allowed := changeOf(t, "caBundle", `"certificates of the directory"`, `""`)
	if err := h.Configs.UpdateProviderConfig(t.Context(), allowed, changeEntry(2), nil, allowRebind); err != nil {
		t.Fatalf("a change that the check allows: %v", err)
	}

	wantVersion(t, h, 2)
}

// testEnableNeedsReach proves that an enable, and a change of AutoCreate to true, run the
// check of the caller with each holder of the reach, that a refusal and a missing check
// change nothing, and that the opposite changes run no check.
func testEnableNeedsReach(t *testing.T, h Harness) {
	t.Helper()

	stored := newStored(1)
	stored.Enabled, stored.AutoCreate = false, false
	createStored(t, h, stored)
	mustSubject(t, h.Store, "prn-1", rebindID+":one", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-2", rebindID+":two", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-other", "corp:one", principal.SourceLDAP)
	seedHolders(t, h)

	next := func(version int64, enabled, autoCreate bool) session.ProviderConfig {
		p := newStored(version)
		p.Enabled, p.AutoCreate = enabled, autoCreate

		return p
	}

	calls := 0
	refuse := func(_ context.Context, _ principal.GroupReads, principals, groups []string) error {
		calls++

		if !slices.Equal(principals, []string{"prn-2"}) ||
			!slices.Equal(groups, []string{"grp-active", "grp-mapped", "grp-suspended"}) {
			t.Errorf("the check got %q and %q", principals, groups)
		}

		return errRefused
	}

	for what, enabled := range map[string]bool{"enable": true, "automatic accounts": false} {
		p := next(2, enabled, !enabled)

		wantErr(t, what, h.Configs.UpdateProviderConfig(t.Context(), p, changeEntry(2), nil, refuse), errRefused)
		wantErr(t, what+" with no check",
			h.Configs.UpdateProviderConfig(t.Context(), p, changeEntry(2), nil, nil), identity.ErrDenied)
		wantVersion(t, h, 1)
	}

	if calls != len([]string{"enable", "automatic accounts"}) {
		t.Errorf("%d checks, want one for each change", calls)
	}

	on := next(2, true, true)
	if err := h.Configs.UpdateProviderConfig(t.Context(), on, changeEntry(2), nil, allowRebind); err != nil {
		t.Fatalf("an enable that the check allows: %v", err)
	}

	// These changes let nobody in, so they pass with a check that refuses.
	off := next(3, false, false)
	if err := h.Configs.UpdateProviderConfig(t.Context(), off, changeEntry(3), nil, refuse); err != nil {
		t.Fatalf("a disable with no reach: %v", err)
	}

	wantVersion(t, h, 3)
}

// testCreateNeedsReach proves that a create of an LDAP provider for an ID with people and
// no stored provider runs the check of the caller with each holder of the reach, that a
// refusal and a missing check change nothing, and that an ID with no people has no
// holder. The operator can remove a provider of the configuration, and its people stay.
func testCreateNeedsReach(t *testing.T, h Harness) {
	t.Helper()
	boundPerson(t, h)
	mustSubject(t, h.Store, "prn-2", rebindID+":two", principal.SourceLDAP)
	mustSubject(t, h.Store, "prn-other", "corp:one", principal.SourceLDAP)
	// An administrator made this person before the first sign-in: there is no record.
	mustSubject(t, h.Store, "prn-made", "made:one", principal.SourceLocal)
	seedHolders(t, h)
	h.Exec(t, `INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind,
		created_at_ms) VALUES ('grt-made', 'principal:prn-made', 'principal', 'prn-made', 'viewer', '@server',
		'@server', 'installation', 1)`)

	before := len(serverEntries(t, h))

	for _, tc := range []*struct {
		p                  session.ProviderConfig
		principals, groups []string
	}{
		{newStored(1), []string{"prn-2"}, []string{"grp-active", "grp-mapped", "grp-suspended"}},
		{sessiontest.NewDirectoryConfig("made", "ldaps://made.example.org"), []string{"prn-made"}, nil},
		{sessiontest.NewDirectoryConfig("empty", "ldaps://empty.example.org"), nil, nil},
	} {
		calls := 0

		refuse := func(_ context.Context, r principal.GroupReads, principals, groups []string) error {
			calls++

			if r == nil || !slices.Equal(principals, tc.principals) || !slices.Equal(groups, tc.groups) {
				t.Errorf("%s: the check got %v, %q and %q", tc.p.ID, r, principals, groups)
			}

			return errRefused
		}

		e := entry(session.ProviderRef(tc.p.ID), at(1))

		wantErr(t, tc.p.ID, h.Configs.CreateProviderConfig(t.Context(), tc.p, e, refuse), errRefused)
		wantErr(t, tc.p.ID+" with no check",
			h.Configs.CreateProviderConfig(t.Context(), tc.p, e, nil), identity.ErrDenied)

		if calls != 1 {
			t.Errorf("%s: %d checks, want 1", tc.p.ID, calls)
		}

		_, err := h.Configs.GetProviderConfig(t.Context(), tc.p.ID)
		wantErr(t, tc.p.ID+" after a refused create", err, session.ErrProviderNotFound)
	}

	wantUntouched(t, h, before)
	createStored(t, h, newStored(1))
	wantVersion(t, h, 1)
}

// testChangeOldVersion proves that a change that read an old version is
// session.ErrProviderChanged before the check of the caller: the check would compare
// settings that the change did not see.
func testChangeOldVersion(t *testing.T, h Harness) {
	t.Helper()
	createStored(t, h, newStored(1))

	calls := 0
	refuse := func(context.Context, principal.GroupReads, []string, []string) error {
		calls++

		return errRefused
	}

	p := changeOf(t, "caBundle", `"certificates of the directory"`, `""`)
	p.Version = 7

	wantErr(t, "a change of an old version",
		h.Configs.UpdateProviderConfig(t.Context(), p, changeEntry(2), nil, refuse), session.ErrProviderChanged)

	if calls != 0 {
		t.Errorf("%d checks, want none", calls)
	}

	wantVersion(t, h, 1)
}

// testChangeDamaged proves that a change of a provider whose stored settings the store
// cannot read needs the reach, because nobody can tell what the change replaces.
func testChangeDamaged(t *testing.T, h Harness) {
	t.Helper()
	createStored(t, h, newStored(1))

	refuse := func(context.Context, principal.GroupReads, []string, []string) error { return errRefused }

	for _, settings := range []string{`{`, `null`, `{"newField":1}`} {
		damage(t, h, settings)
		wantErr(t, "a change of the settings "+settings,
			h.Configs.UpdateProviderConfig(t.Context(), newStored(2), changeEntry(2), nil, refuse), errRefused)
		wantVersion(t, h, 1)
	}
}

// errRefused is the refusal of the check of a test.
var errRefused = errors.New("the check refuses the caller")

// testChangeNeedsNoReach proves that a change of another setting does not run the
// check, so a caller with no reach can still change the text of a provider.
func testChangeNeedsNoReach(t *testing.T, h Harness) {
	t.Helper()
	createStored(t, h, newStored(1))

	refuse := func(context.Context, principal.GroupReads, []string, []string) error { return errRefused }

	p := changeOf(t, "emailAttribute", `"mail"`, `"otherMail"`)
	p.DisplayName, p.Enabled = "Another name", false

	if err := h.Configs.UpdateProviderConfig(t.Context(), p, changeEntry(2), nil, refuse); err != nil {
		t.Fatalf("a change of another setting: %v", err)
	}

	wantVersion(t, h, 2)
}
