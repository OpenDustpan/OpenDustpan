package storetest

import (
	"context"
	"errors"
	"maps"
	"net/netip"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// reachCheck is the check of a caller that a store runs in the write of a
// sign-in provider.
type reachCheck = func(ctx context.Context, r principal.GroupReads, principals, groups []string) error

// allowReach is the check of a caller that has the reach of every person.
func allowReach(context.Context, principal.GroupReads, []string, []string) error { return nil }

// errRefused is the refusal of the check of a case.
var errRefused = errors.New("the check refuses the caller")

// ProviderReachStore is the store that RunProviderReach tests.
type ProviderReachStore interface {
	session.ProviderConfigStore
	session.ProviderStore
	audit.Store
	PutGroupMapping(ctx context.Context, m principal.GroupMapping, e audit.Entry) error
	CreatePrincipal(ctx context.Context, p principal.Principal, e audit.Entry) error
}

// ProviderReachHarness is what RunProviderReach needs: a store, and a function
// that runs one statement that both SQL dialects take.
type ProviderReachHarness struct {
	Store       ProviderReachStore
	ExecForTest func(t *testing.T, statement string)
}

// reachID is the provider ID of the cases.
const reachID = "corp"

// Principals of the cases: grantedID holds a grant, disabledID holds a grant and
// is disabled, foreignID belongs to another provider, and lateID comes after the
// request began.
const (
	grantedID  = "prn-2"
	disabledID = "prn-3"
	foreignID  = "prn-foreign"
	lateID     = "prn-late"
)

// Groups of the cases, without the prefix of their IDs.
const (
	foreignGroup = "foreign"
	lateGroup    = "late"
)

// Versions of the stored provider.
const (
	firstVersion   = 1
	changedVersion = 2
)

// providerClient is the client ID of each provider of the cases.
const providerClient = "dustpan"

// movedClient is the client ID of a change.
const movedClient = "dustpan-moved"

// lateWrites counts the writes that testReachWriteDuring starts.
const lateWrites = 2

// errLateWrite reports a write that ended between the check and the write of the
// provider.
var errLateWrite = errors.New("a write of a person or a mapping ended between the check and the write")

// RunProviderReach proves that the create and the change of a sign-in provider
// run the check of the caller in their transaction, with each principal and
// each group that gives the people of the provider their reach.
func RunProviderReach(t *testing.T, newHarness func(t *testing.T) ProviderReachHarness) {
	t.Helper()

	cases := map[string]func(t *testing.T, h ProviderReachHarness, p session.ProviderConfig){
		"create with people and no record": testCreateNoRecord,
		"create with the same record":      testCreateSameRecord,
		"create with no people":            testCreateNoPeople,
		"create with a mapped group":       testCreateMappedGroup,
		"change of each guarded field":     testChangeGuarded,
		"change of a harmless field":       testChangeHarmless,
		"change of an old version":         testChangeOldVersion,
		"enable":                           testEnable,
		"write before the transaction":     testReachWriteBefore,
		"write during the check":           testReachWriteDuring,
	}

	for name, run := range cases {
		for _, mode := range []session.ProviderMode{session.ModeOIDC, session.ModeOAuth, session.ModeCAS, session.ModeHeader} {
			t.Run(name+"/"+string(mode), func(t *testing.T) {
				t.Parallel()
				run(t, newHarness(t), reachProvider(mode))
			})
		}
	}
}

// reachProvider returns the first version of the provider reachID in mode.
func reachProvider(mode session.ProviderMode) session.ProviderConfig {
	p := session.ProviderConfig{
		CreatedAt:    caseTime(),
		UpdatedAt:    caseTime(),
		ID:           reachID,
		Mode:         mode,
		Issuer:       "https://idp.example",
		DisplayName:  "Corp",
		ClientID:     providerClient,
		SealedSecret: []byte("sealed"),
		Scopes:       []string{"openid"},
		OAuth: session.OAuthSettings{
			AuthorizationURL: "", TokenURL: "", UserinfoURL: "", NameClaim: "", UsernameClaim: "", EmailClaim: "",
		},
		CASServerURL:         "",
		CASSubjectAttribute:  "",
		HeaderPreset:         "",
		HeaderName:           "",
		HeaderIssuer:         "",
		HeaderAudience:       "",
		HeaderKeyURL:         "",
		HeaderSignerARN:      "",
		HeaderClientID:       "",
		HeaderTrustedProxies: nil,
		Directory:            nil,
		Unreadable:           nil,
		Version:              1,
		AutoCreate:           false,
		Enabled:              true,
	}

	if set, ok := reachKinds()[mode]; ok {
		set(&p)
	}

	return p
}

// reachKinds returns the function that sets the settings of each kind of the provider reachID but OIDC.
func reachKinds() map[session.ProviderMode]func(p *session.ProviderConfig) {
	return map[session.ProviderMode]func(p *session.ProviderConfig){
		session.ModeOAuth: func(p *session.ProviderConfig) {
			const hub = "https://hub.example"

			p.Issuer = ""
			p.OAuth = session.OAuthSettings{
				AuthorizationURL: hub + "/authorize", TokenURL: hub + "/token", UserinfoURL: hub + "/user",
				NameClaim: "name", UsernameClaim: "login", EmailClaim: "email",
			}
		},
		session.ModeCAS: func(p *session.ProviderConfig) {
			p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = "", "", nil, nil
			p.CASServerURL, p.CASSubjectAttribute = "https://cas.example/cas", "employeeNumber"
		},
		session.ModeHeader: func(p *session.ProviderConfig) {
			p.Issuer, p.ClientID, p.SealedSecret, p.Scopes = "", "", nil, nil
			p.HeaderPreset, p.HeaderName, p.HeaderAudience = session.HeaderPresetCustom, "X-Auth-Token", providerClient
			p.HeaderIssuer, p.HeaderKeyURL = "proxy.example", "https://proxy.example/jwks.json"
			p.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}
		},
	}
}

// move changes a setting of p that decides who signs in and that the record of
// the provider does not hold, so that only the check of the caller can refuse it.
func move(p *session.ProviderConfig) {
	switch p.Mode {
	case session.ModeCAS:
		// The record compares the normal form of the URL.
		p.CASServerURL = "https://CAS.example/cas/"
	case session.ModeHeader:
		p.HeaderAudience = "another-audience"
	case session.ModeOIDC, session.ModeOAuth, session.ModeSAML, session.ModeLDAP:
		p.ClientID = movedClient
	default:
	}
}

// next returns the change of the stored provider p that sets one thing.
func next(p session.ProviderConfig, set func(p *session.ProviderConfig)) session.ProviderConfig {
	p.Version++
	p.UpdatedAt = p.UpdatedAt.Add(time.Minute)
	set(&p)

	return p
}

func reachEntry() audit.Entry {
	return storetest.ServerChange(caseTime(), session.ProviderRef(reachID))
}

// seedReachPeople makes the people of the case. prn-1 has no grant of its own
// and is in an active, a suspended and an ended membership. prn-2 has a grant,
// and prn-3 has a grant and is disabled. prn-4 has a grant that ended, and
// prn-other belongs to another provider whose ID starts with reachID.
func seedReachPeople(t *testing.T, h ProviderReachHarness) {
	t.Helper()

	for _, p := range [][2]string{
		{"prn-1", "corp:one"},
		{grantedID, "corp:two"},
		{disabledID, "corp:three"},
		{"prn-4", "corp:four"},
		{foreignID, "corp2:one"},
	} {
		seedReachPerson(t, h, p[0], p[1])
	}

	for _, id := range []string{grantedID, disabledID, "prn-4", foreignID} {
		seedReachGrant(t, h, id)
	}

	h.ExecForTest(t, `UPDATE principals SET disabled_at_ms = 5 WHERE id = '`+disabledID+`'`)
	h.ExecForTest(t, `UPDATE grants SET revoked_at_ms = 5 WHERE subject_id = 'prn-4'`)

	for _, id := range []string{"active", "ended", foreignGroup, "suspended"} {
		seedReachGroup(t, h, id)
	}

	const member = `INSERT INTO group_members (group_id, principal_id, added_at_ms, removed_at_ms, state,
		suspended_at_ms) VALUES `

	h.ExecForTest(t, member+`('grp-active', 'prn-1', 1, NULL, 'active', 0)`)
	h.ExecForTest(t, member+`('grp-ended', 'prn-1', 1, 2, 'active', 0)`)
	h.ExecForTest(t, member+`('grp-foreign', 'prn-foreign', 1, NULL, 'active', 0)`)
	h.ExecForTest(t, member+`('grp-suspended', 'prn-1', 1, NULL, 'suspended', 2)`)
}

func seedReachPerson(t *testing.T, h ProviderReachHarness, id, subject string) {
	t.Helper()

	e := storetest.ServerChange(caseTime(), principal.Ref(id))
	if err := h.Store.CreatePrincipal(t.Context(), reachPerson(id, subject), e); err != nil {
		t.Fatalf("create the person %s: %v", id, err)
	}
}

func reachPerson(id, subject string) principal.Principal {
	return principal.Principal{
		CreatedAt: caseTime(), UpdatedAt: caseTime(), DisabledAt: time.Time{}, ID: id, Subject: subject,
		DisplayName: "", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: false,
	}
}

func seedReachGrant(t *testing.T, h ProviderReachHarness, id string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO grants (id, subject, subject_kind, subject_id, role, object, target, object_kind,
		created_at_ms) VALUES ('grt-`+id+`', 'principal:`+id+`', 'principal', '`+id+`', 'viewer', '@server',
		'@server', 'installation', 1)`)
}

func seedReachGroup(t *testing.T, h ProviderReachHarness, name string) {
	t.Helper()
	h.ExecForTest(t, `INSERT INTO principal_groups (id, name, name_key, created_at_ms, updated_at_ms)
		VALUES ('grp-`+name+`', '`+name+`', '`+name+`', 1, 1)`)
}

// reachMapping maps a group value of the provider id to the group grp-<group>.
func reachMapping(id, group string) principal.GroupMapping {
	return principal.GroupMapping{
		CreatedAt: caseTime(), Source: principal.MembershipSourceClaim, SourceID: id, ClaimValue: "ops",
		GroupID: "grp-" + group, CreatedBy: "admin",
	}
}

func seedReachMapping(t *testing.T, h ProviderReachHarness, id, group string) {
	t.Helper()

	m := reachMapping(id, group)

	e := storetest.ServerChange(caseTime(), principal.GroupRef(m.GroupID))
	if err := h.Store.PutGroupMapping(t.Context(), m, e); err != nil {
		t.Fatalf("map the group %s: %v", group, err)
	}
}

// reachHolders are the principals and the groups that a check gets.
type reachHolders struct {
	principals, groups []string
}

// seededHolders are the holders that seedReachPeople makes for reachID.
func seededHolders() reachHolders {
	return reachHolders{
		principals: []string{grantedID, disabledID}, groups: []string{"grp-active", "grp-suspended"},
	}
}

// wantRefusals runs write with a check that refuses and with no check. Both
// must refuse, the check must get exactly the principals and the groups, and
// the write must leave no audit entry.
func (h ProviderReachHarness) wantRefusals(
	t *testing.T, what string, want reachHolders, write func(reach reachCheck) error,
) {
	t.Helper()

	before, calls := countReachEntries(t, h), 0

	err := write(func(_ context.Context, r principal.GroupReads, principals, groups []string) error {
		calls++

		if r == nil || !slices.Equal(principals, want.principals) || !slices.Equal(groups, want.groups) {
			t.Errorf("%s: the check got %v, %q and %q; want %q and %q", what, r, principals, groups,
				want.principals, want.groups)
		}

		return errRefused
	})
	if !errors.Is(err, errRefused) || calls != 1 {
		t.Fatalf("%s: err = %v after %d checks, want the refusal of one check", what, err, calls)
	}

	if err := write(nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("%s with no check: err = %v, want ErrDenied", what, err)
	}

	if after := countReachEntries(t, h); after != before {
		t.Errorf("%s: %d entries, want %d: a refused write has none in the store", what, after, before)
	}
}

func countReachEntries(t *testing.T, h ProviderReachHarness) int {
	t.Helper()

	list, err := h.Store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit entries: %v", err)
	}

	return len(list.Entries)
}

// create returns the create of p with a check.
func (h ProviderReachHarness) create(t *testing.T, p session.ProviderConfig) func(reach reachCheck) error {
	t.Helper()

	return func(reach reachCheck) error {
		return h.Store.CreateProviderConfig(t.Context(), p, reachEntry(), reach)
	}
}

// update returns the change of the stored provider to p with a check.
func (h ProviderReachHarness) update(t *testing.T, p session.ProviderConfig) func(reach reachCheck) error {
	t.Helper()

	return func(reach reachCheck) error {
		return h.Store.UpdateProviderConfig(t.Context(), p, reachEntry(), nil, reach)
	}
}

func mustReachWrite(t *testing.T, what string, err error) {
	t.Helper()

	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// wantNoProvider checks that the store has no provider reachID.
func wantNoProvider(t *testing.T, h ProviderReachHarness) {
	t.Helper()

	if _, err := h.Store.GetProviderConfig(t.Context(), reachID); !errors.Is(err, session.ErrProviderNotFound) {
		t.Fatalf("read after a refused create: %v, want ErrProviderNotFound", err)
	}
}

// wantReachVersion checks the version of the stored provider reachID.
func wantReachVersion(t *testing.T, h ProviderReachHarness, version int64) {
	t.Helper()

	got, err := h.Store.GetProviderConfig(t.Context(), reachID)
	if err != nil || got.Version != version {
		t.Fatalf("provider = version %d, %v; want version %d", got.Version, err, version)
	}
}

// testCreateNoRecord proves the refusal for an ID whose people an administrator
// made before the provider. The refused create leaves no record of the ID.
func testCreateNoRecord(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()
	seedReachPeople(t, h)
	h.wantRefusals(t, "create", seededHolders(), h.create(t, p))
	wantNoProvider(t, h)

	probe, err := h.Store.BindProvider(t.Context(), reachID, "https://probe.example", caseTime())
	if err != nil || probe != "https://probe.example" {
		t.Fatalf("record after a refused create = %q, %v; want none", probe, err)
	}
}

// testCreateSameRecord proves the refusal for an ID that has a record of the
// same identity provider and no stored provider. Another client of the identity
// provider passes the compare of the record, so only the check stops it.
func testCreateSameRecord(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()

	// A create and a delete leave the record.
	mustReachWrite(t, "create the first provider", h.create(t, p)(allowReach))
	mustReachWrite(
		t,
		"delete the first provider",
		h.Store.DeleteProviderConfig(t.Context(), reachID, reachEntry(), nil),
	)
	seedReachPeople(t, h)

	move(&p)

	if p.Mode == session.ModeOAuth {
		p.OAuth.AuthorizationURL, p.OAuth.TokenURL = "https://other.example/authorize", "https://other.example/token"
	}

	h.wantRefusals(t, "create", seededHolders(), h.create(t, p))
	wantNoProvider(t, h)

	mustReachWrite(t, "create that the check allows", h.create(t, p)(allowReach))
	wantReachVersion(t, h, firstVersion)
}

// testCreateNoPeople proves that an ID with no people and no mapped group has
// no holder, also when another provider has both.
func testCreateNoPeople(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()
	seedReachPerson(t, h, foreignID, "corp2:one")
	seedReachGrant(t, h, foreignID)
	seedReachGroup(t, h, foreignGroup)
	seedReachMapping(t, h, "corp2", foreignGroup)

	h.wantRefusals(t, "create", reachHolders{principals: nil, groups: nil}, h.create(t, p))
	mustReachWrite(t, "create", h.create(t, p)(allowReach))
	wantReachVersion(t, h, firstVersion)
}

// testCreateMappedGroup proves that a group that a mapping of the ID fills
// counts when no person of the ID exists.
func testCreateMappedGroup(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()
	seedReachGroup(t, h, "mapped")
	seedReachMapping(t, h, reachID, "mapped")
	h.wantRefusals(t, "create", reachHolders{principals: nil, groups: []string{"grp-mapped"}}, h.create(t, p))
	wantNoProvider(t, h)
}

// guardedChanges returns a change of each guarded field that a change of a
// provider in mode can have, by name.
func guardedChanges(mode session.ProviderMode) map[string]func(p *session.ProviderConfig) {
	out := map[string]func(p *session.ProviderConfig){
		"auto create":                   func(p *session.ProviderConfig) { p.AutoCreate = true },
		"a disable with another change": func(p *session.ProviderConfig) { p.Enabled = false; move(p) },
	}

	kinds := map[session.ProviderMode]map[string]func(p *session.ProviderConfig){
		session.ModeOIDC: {
			"issuer": func(p *session.ProviderConfig) { p.Issuer = "https://IDP.example/" },
		},
		session.ModeOAuth: {
			"authorization URL": func(p *session.ProviderConfig) { p.OAuth.AuthorizationURL = "https://other.example/a" },
			"token URL":         func(p *session.ProviderConfig) { p.OAuth.TokenURL = "https://other.example/t" },
			"user-info URL":     func(p *session.ProviderConfig) { p.OAuth.UserinfoURL = "https://HUB.example/user" },
		},
		session.ModeCAS: {
			"server URL":        func(p *session.ProviderConfig) { p.CASServerURL = "https://other.example/cas" },
			"subject attribute": func(p *session.ProviderConfig) { p.CASSubjectAttribute = "mail" },
		},
		session.ModeHeader: {
			"header name":   func(p *session.ProviderConfig) { p.HeaderName = "X-Other-Token" },
			"header issuer": func(p *session.ProviderConfig) { p.HeaderIssuer = "other.example" },
			"audience":      func(p *session.ProviderConfig) { p.HeaderAudience = "another-audience" },
			"key URL":       func(p *session.ProviderConfig) { p.HeaderKeyURL = "https://other.example/jwks.json" },
			"trusted proxies": func(p *session.ProviderConfig) {
				p.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.6/32")}
			},
		},
	}

	maps.Copy(out, kinds[mode])

	if mode == session.ModeOIDC || mode == session.ModeOAuth {
		out["client ID"] = func(p *session.ProviderConfig) { p.ClientID = movedClient }
		out["secret"] = func(p *session.ProviderConfig) { p.SealedSecret = []byte("sealed again") }
		out["scopes"] = func(p *session.ProviderConfig) { p.Scopes = []string{"openid", "groups"} }
	}

	return out
}

// testChangeGuarded proves that a change of each field that decides who signs
// in runs the check, and that a refusal keeps the stored provider.
func testChangeGuarded(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()
	mustReachWrite(t, "create", h.create(t, p)(allowReach))
	seedReachPeople(t, h)

	for name, set := range guardedChanges(p.Mode) {
		h.wantRefusals(t, name, seededHolders(), h.update(t, next(p, set)))
		wantReachVersion(t, h, firstVersion)
	}

	changed := next(p, move)
	mustReachWrite(t, "change that the check allows", h.update(t, changed)(allowReach))
	wantReachVersion(t, h, changedVersion)
}

// testChangeHarmless proves that a caller with no reach can still change the
// names, disable the provider and end the automatic create.
func testChangeHarmless(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()

	p.AutoCreate = true
	mustReachWrite(t, "create", h.create(t, p)(allowReach))
	seedReachPeople(t, h)

	refuse := func(context.Context, principal.GroupReads, []string, []string) error { return errRefused }

	changed := next(p, func(p *session.ProviderConfig) {
		p.DisplayName, p.AutoCreate, p.Enabled = "Another name", false, false
		if p.Mode == session.ModeOAuth {
			p.OAuth.NameClaim, p.OAuth.UsernameClaim, p.OAuth.EmailClaim = "a", "b", "c"
		}
	})
	mustReachWrite(t, "change of the names", h.update(t, changed)(refuse))
	wantReachVersion(t, h, changedVersion)
}

// testChangeOldVersion proves that a change that read an old version gets
// session.ErrProviderChanged before the check: the check would compare settings
// that the change did not see.
func testChangeOldVersion(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()
	mustReachWrite(t, "create", h.create(t, p)(allowReach))

	calls := 0
	refuse := func(context.Context, principal.GroupReads, []string, []string) error {
		calls++

		return errRefused
	}

	stale := next(p, func(p *session.ProviderConfig) { move(p); p.Version = 7 })
	if err := h.update(t, stale)(refuse); !errors.Is(err, session.ErrProviderChanged) || calls != 0 {
		t.Fatalf("change of an old version: err = %v after %d checks, want ErrProviderChanged after none", err, calls)
	}

	wantReachVersion(t, h, firstVersion)
}

// testEnable proves that the enable of a disabled provider runs the check. The
// provider can get its people while it is disabled.
func testEnable(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()

	p.Enabled = false
	mustReachWrite(t, "create", h.create(t, p)(allowReach))
	seedReachPeople(t, h)

	enabled := next(p, func(p *session.ProviderConfig) { p.Enabled = true })
	h.wantRefusals(t, "enable", seededHolders(), h.update(t, enabled))

	got, err := h.Store.GetProviderConfig(t.Context(), reachID)
	if err != nil || got.Enabled {
		t.Fatalf("provider after a refused enable = %+v, %v; want it disabled", got, err)
	}

	mustReachWrite(t, "enable that the check allows", h.update(t, enabled)(allowReach))
	wantReachVersion(t, h, changedVersion)
}

// testReachWriteBefore proves that a person and a mapping that commit after the
// request began, and before the transaction of the write, count.
func testReachWriteBefore(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()

	write := h.create(t, p)

	seedReachPerson(t, h, lateID, "corp:late")
	seedReachGrant(t, h, lateID)
	seedReachGroup(t, h, lateGroup)
	seedReachMapping(t, h, reachID, lateGroup)

	h.wantRefusals(t, "create", reachHolders{principals: []string{lateID}, groups: []string{"grp-late"}}, write)
	wantNoProvider(t, h)
}

// writeWait is how long testReachWriteDuring gives a concurrent write to commit
// inside the transaction of the create. It must not.
const writeWait = 300 * time.Millisecond

// testReachWriteDuring proves that no person and no mapping of the ID commits
// between the check and the write: such a write waits for the create. So each
// person and each mapping is visible to the check, or comes after the provider.
func testReachWriteDuring(t *testing.T, h ProviderReachHarness, p session.ProviderConfig) {
	t.Helper()
	seedReachGroup(t, h, lateGroup)

	ctx := t.Context()
	done := make(chan error, lateWrites)
	started := false

	err := h.create(t, p)(func(context.Context, principal.GroupReads, []string, []string) error {
		started = true

		go func() {
			done <- h.Store.CreatePrincipal(ctx, reachPerson(lateID, "corp:late"),
				storetest.ServerChange(caseTime(), principal.Ref(lateID)))
		}()
		go func() {
			done <- h.Store.PutGroupMapping(ctx, reachMapping(reachID, lateGroup),
				storetest.ServerChange(caseTime(), principal.GroupRef("grp-late")))
		}()

		select {
		case err := <-done:
			done <- err

			return errLateWrite
		case <-time.After(writeWait):
			return nil
		}
	})
	if err != nil || !started {
		t.Fatalf("create: %v, check run %t; want no error after the check", err, started)
	}

	for range lateWrites {
		if err := <-done; err != nil {
			t.Errorf("write after the create: %v", err)
		}
	}

	wantReachVersion(t, h, firstVersion)
}
