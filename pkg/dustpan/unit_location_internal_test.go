package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// The callers of the location test. The token of a caller is its subject.
const (
	locationOwner  = "owner"  // holds every action
	locationMember = "member" // holds unit:manage, and no action on a profile
	locationMaker  = "maker"  // holds unit:manage and collection:create-unit
)

// The connections of the namespace.
const (
	firstConnection  = "gitconn-11111111111111111111111111111111"
	secondConnection = "gitconn-22222222222222222222222222222222"
)

type subjectFromToken struct{}

func (subjectFromToken) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	var p identity.Principal

	p.Subject, p.Kind = token, identity.KindPerson

	return p, nil
}

// locationAuthorizer refuses each caller but the owner the profile actions, and
// the member collection:create-unit too. reads lets each caller read a profile, and
// each caller holds every action on the object open.
type locationAuthorizer struct {
	identity.Authorizer

	open  string
	reads bool
	// only, when set, is the one action that each caller holds on a profile.
	only identity.Action
}

func (a *locationAuthorizer) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	switch {
	case a.only != "" && action == a.only, p.Subject == locationOwner,
		a.open != "" && obj.String() == a.open, action == identity.ActionProfileRead && a.reads:
		return nil
	case strings.HasPrefix(string(action), "profile:"),
		action == identity.ActionCollectionCreateUnit && p.Subject != locationMaker:
		return fmt.Errorf("%w: %s", identity.ErrDenied, action)
	default:
		return nil
	}
}

// movingForge has two connections. A test changes the default one.
type movingForge struct {
	forge.Store

	byDefault string
}

func (f *movingForge) GetConnection(
	ctx context.Context, ns namespace.Name, id string,
) (forge.ConnectionRecord, error) {
	return f.all().GetConnection(ctx, ns, id)
}

func (f *movingForge) ListConnections(ctx context.Context, ns namespace.Name) ([]forge.ConnectionRecord, error) {
	return f.all().ListConnections(ctx, ns)
}

func (f *movingForge) all() fakeForge {
	return fakeForge{records: []forge.ConnectionRecord{
		forgeRecord("acme", firstConnection, f.byDefault == firstConnection),
		forgeRecord("acme", secondConnection, f.byDefault == secondConnection),
	}, getErr: nil, listErr: nil}
}

// locationRig is a settings API and the job port on one store. The unit net is in
// the collection team.
type locationRig struct {
	env   artifactEnv
	api   http.Handler
	port  jobProfiles
	authz *locationAuthorizer
	forge *movingForge
	unit  identity.Object
	team  identity.Object
	// key is the Idempotency-Key of each request, or empty.
	key string
}

func newLocationRig(t *testing.T) *locationRig {
	t.Helper()

	env := artifactWiring(t)
	authz := &locationAuthorizer{Authorizer: identity.AdminOnly{}, open: "", reads: false, only: ""}
	conns := &movingForge{Store: nil, byDefault: firstConnection}

	env.cfg.authenticator, env.cfg.authorizer = subjectFromToken{}, authz
	env.cfg.unitSettingsStore, env.cfg.gitHost.store = env.store.UnitSettings(), conns
	env.cfg.profiles.store, env.cfg.profiles.sessions = env.store.Profiles(), env.store.ProfileSessions()
	env.cfg.profiles.attachments = env.store.ProfileAttachments()
	env.cfg.idempotencyStore = env.store.Idempotency(env.cfg.secretWrapper)

	r := &locationRig{
		env: env, api: nil, authz: authz, forge: conns, unit: identity.Object{}, team: identity.Object{},
		key:  "",
		port: jobProfiles{attachments: nil, profiles: nil, settings: nil, gates: nil, log: nil},
	}
	r.place(t, "net", "team")

	var (
		ok  bool
		err error
	)

	r.api, ok, err = newUnitSettingsHandler(env.svc, env.cfg, nil)
	if err != nil || !ok {
		t.Fatalf("settings handler = %v, %v", ok, err)
	}

	planner := settingsPlanner{
		base:        jobPlanner{pools: noPools(), connections: storeConnections{connections: conns}},
		settings:    env.cfg.unitSettingsStore,
		connections: conns,
	}
	r.port.settings = &planner

	return r
}

// place makes the unit and the team of the rig: the unit name in a new collection.
func (r *locationRig) place(t *testing.T, name, coll string) {
	t.Helper()

	ctx, st, ns := t.Context(), r.env.store, r.env.ns
	bare := seedUnit(t, st, ns, "opentofu", name)
	c := collection.Collection{
		CreatedAt: ns.CreatedAt,
		ID:        "col-" + coll,
		Ref:       collection.Ref{Namespace: ns.Name, Name: collection.Name(coll)},
	}

	if err := st.CreateCollection(ctx, c, ns.Fence(), nsChange(ns.CreatedAt, ns.Name, coll)); err != nil {
		t.Fatal(err)
	}

	move := collection.Move{
		Unit: collection.UnitRef{Namespace: ns.Name, Tool: "opentofu", Name: name}, From: "", To: c.Ref, ToID: c.ID,
		EndsLock: true,
	}
	if err := st.SetUnitCollection(ctx, move, ns.Fence(), nsChange(ns.CreatedAt, ns.Name, name)); err != nil {
		t.Fatal(err)
	}

	unit, err := (jobUnits{facts: newInventoryFacts(r.env.cfg)}).Unit(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}

	r.unit, r.team = unit, identity.CollectionObject(ns.Name, coll).WithCollectionID(c.ID)
}

// attach makes the profile name with the imports and attaches it to obj.
func (r *locationRig) attach(t *testing.T, name string, obj identity.Object, imports ...string) {
	t.Helper()

	svc, err := sharedProfileService(r.env.svc, r.env.cfg)
	if err != nil {
		t.Fatal(err)
	}

	var actor profile.Actor

	actor.Principal.Subject, actor.Principal.Kind = locationOwner, identity.KindPerson
	actor.By.Channel = audit.ChannelAPI

	p, _, err := svc.Create(t.Context(), &actor, r.env.ns.Name, profile.NewProfile{
		Name: profile.Name(
			name,
		),
		Document: []byte("schemaVersion: 1\nimports: [" + strings.Join(imports, ", ") + "]\n"),
		Reason:   "",
	})
	if err != nil {
		t.Fatal(err)
	}

	if obj == (identity.Object{}) {
		return
	}

	a, err := profile.NewAttachment(profile.AttachmentParams{
		ID: profile.NewAttachmentID(), Profile: p.ID, Object: obj, Tag: "", Position: 1, Authority: "prn-1",
		CreatedBy: locationOwner, CreatedAt: r.env.ns.CreatedAt, Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	entry := nsChange(r.env.ns.CreatedAt, r.env.ns.Name, "attach")

	err = r.env.store.ProfileAttachments().Attach(t.Context(), a, r.env.ns.Fence(), []audit.Entry{entry})
	if err != nil {
		t.Fatal(err)
	}
}

func locationBody(conn, repo, dir string) string {
	return fmt.Sprintf(`{"executor":"","pool":"","codeLocation":{"connection":%q,"repository":%q,"ref":"main",`+
		`"directory":%q},"writeBack":{"delivery":"","files":[]},"reviewRequests":{"enabled":false},"steps":[]}`,
		conn, repo, dir)
}

// call sends one request as the caller to target, a method and a path, and returns the status and the body.
func (r *locationRig) call(t *testing.T, caller, target, body string, version int64) (int, string) {
	t.Helper()

	method, path, _ := strings.Cut(target, " ")
	req := httptest.NewRequestWithContext(t.Context(), method,
		"/api/dustpan/v1/namespaces/acme/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+caller)
	req.Header.Set("If-Match", strconv.Quote(strconv.FormatInt(version, 10)))

	if r.key != "" {
		req.Header.Set("Idempotency-Key", r.key)
	}

	rec := httptest.NewRecorder()
	r.api.ServeHTTP(rec, req)

	return rec.Code, rec.Body.String()
}

func (r *locationRig) put(t *testing.T, caller, conn, repo, dir string) (int, string) {
	t.Helper()

	return r.call(t, caller, "PUT units/"+r.unit.UnitID()+"/settings",
		locationBody(conn, repo, dir), r.stored(t).Version)
}

func (r *locationRig) mustPut(t *testing.T, caller, conn, repo, dir string) {
	t.Helper()

	if code, body := r.put(t, caller, conn, repo, dir); code != http.StatusOK {
		t.Fatalf("PUT %s %s as %s = %d %s", conn, repo, caller, code, body)
	}
}

// store writes the settings as a writer that knows no approval.
func (r *locationRig) store(t *testing.T, s *unitsettings.Settings, version int64) {
	t.Helper()

	entry := nsChange(r.env.ns.CreatedAt, r.env.ns.Name, "settings")
	if _, err := r.env.store.UnitSettings().Put(t.Context(), s, version, r.env.ns.Fence(), entry); err != nil {
		t.Fatal(err)
	}
}

func (r *locationRig) stored(t *testing.T) unitsettings.Settings {
	t.Helper()

	s, err := r.env.store.UnitSettings().Get(t.Context(), r.unit)
	if err != nil && !errors.Is(err, unitsettings.ErrNotFound) {
		t.Fatal(err)
	}

	return s
}

// denials returns the number of the denied entries of profile actions.
func (r *locationRig) denials(t *testing.T) int {
	t.Helper()

	page, err := r.env.store.List(t.Context(), r.env.ns.Name, audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	n := 0

	for i := range page.Entries {
		if page.Entries[i].Outcome == audit.OutcomeDenied && strings.HasPrefix(page.Entries[i].Action, "profile:") {
			n++
		}
	}

	return n
}

// starts reports whether a job from the location would get the profiles.
func (r *locationRig) starts(t *testing.T, conn, repo string) error {
	t.Helper()

	return r.port.CheckLocation(t.Context(), r.unit, plannerLocation(conn, repo, "main", ""))
}

// refused checks that the answer is a recorded 403 and that nothing changed.
func (r *locationRig) refused(t *testing.T, code int, body string, before unitsettings.Settings, denials int) {
	t.Helper()

	if code != http.StatusForbidden || !strings.Contains(body, "access.denied") ||
		!strings.Contains(body, "profile:attach and profile:open") {
		t.Errorf("answer = %d %s, want 403 access.denied that names the actions", code, body)
	}

	after := r.stored(t)
	if !unitsettings.Equal(&before, &after) || before.Version != after.Version {
		t.Errorf("settings = %+v, want no change of %+v", after, before)
	}

	if got := r.denials(t); got != denials+1 {
		t.Errorf("denied entries = %d, want %d", got, denials+1)
	}
}

// TestLocationOfCoveredUnit runs the attack on the code location of a unit: a
// person with unit:manage and no action on the profile points the unit at their
// own repository.
func TestLocationOfCoveredUnit(t *testing.T) {
	t.Parallel()

	// A generated workspace ID can contain "app". Its random suffix
	// cannot contain the dash in this profile name.
	const hiddenProfile = "private-app"

	namespaceObject := func(r *locationRig) identity.Object { return identity.NamespaceObject(r.env.ns.Name) }

	for name, row := range map[string]struct {
		attach func(t *testing.T, r *locationRig)
		attack func(t *testing.T, r *locationRig) (int, string)
	}{
		"another repository": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.unit) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.put(t, locationMember, firstConnection, "evil/infra", "")
			},
		},
		"another connection": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.unit) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.put(t, locationMember, secondConnection, "acme/infra", "")
			},
		},
		"through the collection": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.team) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.put(t, locationMember, firstConnection, "evil/infra", "")
			},
		},
		"a maker of units in the collection changes a set location": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.team) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.put(t, locationMaker, firstConnection, "evil/infra", "")
			},
		},
		"through the namespace": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, namespaceObject(r)) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.put(t, locationMember, firstConnection, "evil/infra", "")
			},
		},
		"no repository": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.unit) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.put(t, locationMember, "", "", "")
			},
		},
		"a reset": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.unit) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.call(t, locationMember, "DELETE units/"+r.unit.UnitID()+"/settings", "",
					r.stored(t).Version)
			},
		},
		"a bulk call": {
			func(t *testing.T, r *locationRig) { t.Helper(); r.attach(t, hiddenProfile, r.unit) },
			func(t *testing.T, r *locationRig) (int, string) {
				t.Helper()

				return r.bulk(t, locationMember, "evil/infra")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newLocationRig(t)
			r.mustPut(t, locationMember, firstConnection, "acme/infra", "")
			row.attach(t, r)

			if err := r.starts(t, firstConnection, "acme/infra"); err != nil {
				t.Fatalf("a start before the attack = %v, want nil", err)
			}

			before, denials := r.stored(t), r.denials(t)
			code, body := row.attack(t, r)
			r.refused(t, code, body, before, denials)

			if strings.Contains(body, hiddenProfile) {
				t.Errorf("answer = %s, want no name of a profile that the caller cannot read", body)
			}
		})
	}
}

// bulk sends a bulk call for the unit, and returns the status of its item.
func (r *locationRig) bulk(t *testing.T, caller, repo string) (int, string) {
	t.Helper()

	code, body := r.call(t, caller, "POST unit-settings/bulk-put", fmt.Sprintf(
		`{"units":[{"id":%q,"version":%d}],"settings":%s}`,
		r.unit.UnitID(), r.stored(t).Version, locationBody(firstConnection, repo, ""),
	), 0)

	type problem struct {
		Code int `json:"code"`
	}

	type item struct {
		Error *problem `json:"error"`
	}

	var out struct {
		Results []item `json:"results"`
	}

	if err := json.Unmarshal([]byte(body), &out); err != nil || len(out.Results) != 1 {
		t.Fatalf("bulk = %d %s", code, body)
	}

	if out.Results[0].Error == nil {
		return code, body
	}

	return out.Results[0].Error.Code, body
}

// TestLocationFirst sets the first location of a covered unit.
func TestLocationFirst(t *testing.T) {
	t.Parallel()

	for name, row := range map[string]struct {
		caller string
		object func(r *locationRig) identity.Object
		want   int
	}{
		"a member, on the unit":           {locationMember, func(r *locationRig) identity.Object { return r.unit }, 403},
		"a maker, on the unit":            {locationMaker, func(r *locationRig) identity.Object { return r.unit }, 403},
		"a member, on the collection":     {locationMember, func(r *locationRig) identity.Object { return r.team }, 403},
		"a maker, on the collection":      {locationMaker, func(r *locationRig) identity.Object { return r.team }, 200},
		"a maker, on the whole namespace": {locationMaker, func(*locationRig) identity.Object { return identity.NamespaceObject("acme") }, 403},
		"the owner, on the unit":          {locationOwner, func(r *locationRig) identity.Object { return r.unit }, 200},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newLocationRig(t)
			r.attach(t, "app", row.object(r))

			code, body := r.put(t, row.caller, "", "acme/infra", "")
			if code != row.want {
				t.Fatalf("answer = %d %s, want %d", code, body, row.want)
			}

			err := r.starts(t, firstConnection, "acme/infra")
			if row.want == http.StatusOK && err != nil {
				t.Errorf("a start = %v, want nil", err)
			}

			if row.want != http.StatusOK && !errors.Is(err, job.ErrSecretsWithheld) {
				t.Errorf("a start = %v, want ErrSecretsWithheld", err)
			}
		})
	}
}

// TestLocationKeepsOtherWrites changes another field of a covered unit, and then
// the default connection of the namespace.
func TestLocationKeepsOtherWrites(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.mustPut(t, locationOwner, "", "acme/infra", "")
	r.attach(t, "app", r.unit)

	denials := r.denials(t)
	r.mustPut(t, locationMember, "", "acme/infra", "web")

	if err := r.starts(t, firstConnection, "acme/infra"); err != nil || r.denials(t) != denials {
		t.Fatalf("a start after a write of the directory = %v with %d denials, want nil with %d", err,
			r.denials(t), denials)
	}

	r.forge.byDefault = secondConnection

	withheld := func(when string) {
		t.Helper()

		err := r.starts(t, secondConnection, "acme/infra")
		if !errors.Is(err, job.ErrSecretsWithheld) ||
			!strings.Contains(err.Error(), "profile:attach and profile:open") {
			t.Errorf("a start %s = %v, want ErrSecretsWithheld that names the actions", when, err)
		}
	}

	withheld("after a new default connection")
	r.mustPut(t, locationMember, "", "acme/infra", "web")
	withheld("after a save with unit:manage")
	r.mustPut(t, locationOwner, "", "acme/infra", "db")
	withheld("after a save of the owner that changes another field")
	r.mustPut(t, locationOwner, "", "acme/infra", "db")
	withheld("after the owner sent the same settings again")
	r.mustPut(t, locationOwner, "", "acme/other", "db")

	if err := r.starts(t, secondConnection, "acme/other"); !errors.Is(err, job.ErrSecretsWithheld) {
		t.Errorf("a start after the owner changed only the repository = %v, want ErrSecretsWithheld", err)
	}

	r.mustPut(t, locationMember, "", "acme/other", "db")
	r.mustPut(t, locationOwner, secondConnection, "acme/infra", "db")

	if err := r.starts(t, secondConnection, "acme/infra"); err != nil {
		t.Errorf("a start after the owner named the connection = %v, want nil", err)
	}
}

// TestLocationWithNoApproval writes a location to the store, as a writer that
// skips the check of the API does.
func TestLocationWithNoApproval(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.mustPut(t, locationOwner, firstConnection, "acme/infra", "")
	r.attach(t, "app", r.unit)

	write := func(repo string, approval *unitsettings.Approval) error {
		s := *unitRecord("", plannerLocation(firstConnection, repo, "main", ""))
		s.Unit, s.Approval = r.unit, approval
		// A value of the caller has no effect.
		s.Approved = unitsettings.ApprovedLocation{Connection: firstConnection, Repository: repo}

		_, err := r.env.store.UnitSettings().Put(t.Context(), &s, r.stored(t).Version, r.env.ns.Fence(),
			nsChange(r.env.ns.CreatedAt, r.env.ns.Name, "settings"))

		return err
	}

	if err := write("evil/infra", nil); err != nil {
		t.Fatal(err)
	}

	if err := r.starts(t, firstConnection, "evil/infra"); !errors.Is(err, job.ErrSecretsWithheld) {
		t.Errorf("a start from a location with no approval = %v, want ErrSecretsWithheld", err)
	}

	evil := unitsettings.LocationOf(firstConnection, "evil/infra")

	if err := write("evil/infra", &unitsettings.Approval{Location: evil, Attachments: nil}); !errors.Is(
		err, unitsettings.ErrConflict,
	) {
		t.Errorf("an approval for other attachments = %v, want ErrConflict", err)
	}

	if err := write("acme/infra", &unitsettings.Approval{Location: evil, Attachments: nil}); !errors.Is(
		err, unitsettings.ErrInvalid,
	) {
		t.Errorf("an approval of another location = %v, want ErrInvalid", err)
	}
}

// TestLocationNamesTheProfile refuses a caller who may read the profile, and one
// who may open the attached profile only.
func TestLocationNamesTheProfile(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.mustPut(t, locationOwner, firstConnection, "acme/infra", "")
	r.attach(t, "base", identity.Object{})
	r.attach(t, "app", r.unit, "base")
	r.authz.reads = true

	if code, body := r.put(t, locationMember, firstConnection, "evil/infra", ""); code != http.StatusForbidden ||
		!strings.Contains(body, "the profile app") {
		t.Errorf("answer = %d %s, want 403 that names the profile app", code, body)
	}

	// The actions on the attached profile do not give the profile that it imports.
	r.authz.open = r.profile(t, "app").String()
	before, denials := r.stored(t), r.denials(t)
	code, body := r.put(t, locationMember, firstConnection, "evil/infra", "")
	r.refused(t, code, body, before, denials)
}

// TestLocationReplay repeats a request with its key after the location changed
// again. The answer of the first request is not for a caller who lost the
// actions.
func TestLocationReplay(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.attach(t, "app", r.unit)

	path := "units/" + r.unit.UnitID() + "/settings"
	body := locationBody(firstConnection, "acme/infra", "")
	r.key, r.authz.open = "first", r.profile(t, "app").String()

	if code, text := r.call(t, locationMember, "PUT "+path, body, 0); code != http.StatusOK {
		t.Fatalf("the first request = %d %s, want 200", code, text)
	}

	r.key, r.authz.open = "", ""
	r.mustPut(t, locationOwner, firstConnection, "acme/other", "")

	r.key = "first"
	before, denials := r.stored(t), r.denials(t)
	code, text := r.call(t, locationMember, "PUT "+path, body, 0)
	r.refused(t, code, text, before, denials)
}

// profile returns the object of the profile name.
func (r *locationRig) profile(t *testing.T, name string) identity.Object {
	t.Helper()

	p, err := r.env.store.Profiles().Get(t.Context(), "acme", profile.RefByName(profile.Name(name)))
	if err != nil {
		t.Fatal(err)
	}

	obj, err := profile.ObjectOf("acme", p.ID)
	if err != nil {
		t.Fatal(err)
	}

	return obj
}

// TestLocationClearedByAnotherWriter clears the repository with no approval. The
// unit keeps its approved location, so the next one is not its first.
func TestLocationClearedByAnotherWriter(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.mustPut(t, locationOwner, firstConnection, "acme/infra", "")
	r.attach(t, "app", r.team)

	s := *unitRecord("", plannerLocation("", "", "", ""))
	s.Unit = r.unit

	r.store(t, &s, 1)

	before, denials := r.stored(t), r.denials(t)
	code, body := r.put(t, locationMaker, firstConnection, "evil/infra", "")
	r.refused(t, code, body, before, denials)
}

// TestLocationNeedsBothActions proves that one action of an attach is not enough.
func TestLocationNeedsBothActions(t *testing.T) {
	t.Parallel()

	for _, only := range []identity.Action{identity.ActionProfileAttach, identity.ActionProfileOpen} {
		t.Run(string(only), func(t *testing.T) {
			t.Parallel()

			r := newLocationRig(t)
			r.mustPut(t, locationOwner, firstConnection, "acme/infra", "")
			r.attach(t, "app", r.unit)
			r.authz.only = only

			before, denials := r.stored(t), r.denials(t)
			code, body := r.put(t, locationMember, firstConnection, "evil/infra", "")
			r.refused(t, code, body, before, denials)
		})
	}
}

// TestLocationSeenConnection proves which writes of the owner with no connection in
// the body approve the location.
func TestLocationSeenConnection(t *testing.T) {
	t.Parallel()

	approved := func(t *testing.T, r *locationRig, conn, repo string) {
		t.Helper()

		if got := r.stored(t).Approved; got != unitsettings.LocationOf(conn, repo) {
			t.Errorf("approved = %+v, want %q %q", got, conn, repo)
		}
	}

	t.Run("the approved connection", func(t *testing.T) {
		t.Parallel()

		r := newLocationRig(t)
		r.mustPut(t, locationOwner, "", "acme/infra", "")
		r.attach(t, "app", r.unit)
		r.mustPut(t, locationOwner, "", "acme/other", "")
		approved(t, r, firstConnection, "acme/other")

		r.mustPut(t, locationOwner, "", "", "")
		approved(t, r, "", "")
	})

	t.Run("no profile", func(t *testing.T) {
		t.Parallel()

		r := newLocationRig(t)
		r.mustPut(t, locationMember, "", "acme/infra", "")
		r.forge.byDefault = secondConnection
		_, readBody := r.call(t, locationOwner, "GET units/"+r.unit.UnitID()+"/settings", "", 0)
		if !strings.Contains(readBody, `"approvalNotice":""`) {
			t.Errorf("read without profiles = %s, want no notice", readBody)
		}

		r.mustPut(t, locationMember, "", "acme/infra", "")
		approved(t, r, secondConnection, "acme/infra")
	})

	t.Run("the answer says that a new default connection waits", func(t *testing.T) {
		t.Parallel()

		r := newLocationRig(t)
		r.mustPut(t, locationOwner, "", "acme/infra", "")
		r.attach(t, "app", r.unit)
		r.forge.byDefault = secondConnection

		notice := `"approvalNotice":"the code location with connection ` + secondConnection
		_, readBody := r.call(t, locationOwner, "GET units/"+r.unit.UnitID()+"/settings", "", 0)
		if !strings.Contains(readBody, notice) {
			t.Errorf("read with profiles = %s, want the notice", readBody)
		}

		if _, body := r.put(t, locationOwner, "", "acme/infra", ""); !strings.Contains(body, notice) {
			t.Errorf("answer = %s, want the notice", body)
		}

		bulk := fmt.Sprintf(`{"units":[{"id":%q,"version":%d}],"settings":%s}`,
			r.unit.UnitID(), r.stored(t).Version, locationBody("", "acme/infra", ""))

		r.key = "bulk-1"
		for _, call := range []string{"write", "replay"} {
			_, body := r.call(t, locationOwner, "POST unit-settings/bulk-put", bulk, 0)
			if !strings.Contains(body, notice) {
				t.Errorf("the bulk %s = %s, want the notice", call, body)
			}
		}

		r.key = ""

		_, body := r.put(t, locationOwner, secondConnection, "acme/infra", "")
		if !strings.Contains(body, `"approvalNotice":""`) {
			t.Errorf("answer = %s, want no notice after the approval", body)
		}
	})

	t.Run("no approval and no connection", func(t *testing.T) {
		t.Parallel()

		r := newLocationRig(t)
		r.attach(t, "app", r.unit)
		r.forge.byDefault = ""

		s := *unitRecord("", plannerLocation("", "acme/infra", "main", ""))
		s.Unit = r.unit

		r.store(t, &s, 0)

		r.mustPut(t, locationOwner, "", "acme/infra", "web")
		approved(t, r, "", "")
	})
}

type damagedLocationAttachments struct {
	profile.Attachments
}

func (damagedLocationAttachments) AttachmentsFor(context.Context, identity.Object) ([]profile.Attachment, error) {
	return nil, fmt.Errorf("stored attachment: %w", profile.ErrInvalid)
}

// TestLocationDamagedAttachment keeps the version readable after the default
// changes. A damaged attachment must not let a caller approve new code.
func TestLocationDamagedAttachment(t *testing.T) {
	t.Parallel()

	r := newLocationRig(t)
	r.mustPut(t, locationOwner, "", "acme/infra", "")
	r.attach(t, "app", r.unit)
	r.forge.byDefault = secondConnection
	r.env.cfg.profiles.attachments = damagedLocationAttachments{Attachments: r.env.cfg.profiles.attachments}

	handler, ok, err := newUnitSettingsHandler(r.env.svc, r.env.cfg, nil)
	if err != nil || !ok || handler == nil {
		t.Fatalf("settings handler is nil = %t, available = %t, error = %v", handler == nil, ok, err)
	}

	r.api = handler
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/dustpan/v1/namespaces/acme/units/"+r.unit.UnitID()+"/settings", nil)
	req.Header.Set("Authorization", "Bearer "+locationOwner)
	rec := httptest.NewRecorder()
	r.api.ServeHTTP(rec, req)

	want := strconv.Quote(strconv.FormatInt(r.stored(t).Version, 10))
	notice := `"approvalNotice":"the code location with connection ` + secondConnection
	if rec.Code != http.StatusOK || rec.Header().Get("ETag") != want || !strings.Contains(rec.Body.String(), notice) {
		t.Fatalf(
			"read = %d, ETag %q, %s, want %s and notice",
			rec.Code,
			rec.Header().Get("ETag"),
			rec.Body.String(),
			want,
		)
	}

	if code, body := r.put(t, locationOwner, secondConnection, "acme/other", ""); code != http.StatusConflict {
		t.Fatalf("change with a damaged attachment = %d, %s, want 409", code, body)
	}
}
