package profileattachsvc_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/expr"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare/outputsharetest"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	attach     = identity.ActionProfileAttach
	open       = identity.ActionProfileOpen
	read       = identity.ActionProfileRead
	manageUnit = identity.ActionUnitManage
)

// authz allows each action but those in deny. A key is an action, a space and
// the wire form of an object.
type authz struct{ deny map[string]bool }

func (a authz) Authorize(_ context.Context, _ identity.Principal, act identity.Action, o identity.Object) error {
	if a.deny[string(act)+" "+o.String()] {
		return fmt.Errorf("%w: %s on %s", identity.ErrDenied, act, o)
	}

	return nil
}

func (authz) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Scope{Namespaces: nil, Collections: nil, Units: nil, Principals: nil}, nil
}

// plainSealer keeps the text as it is: these tests read no secret.
type plainSealer struct{}

func (plainSealer) Encrypt(_ context.Context, _ secret.Scope, in [][]byte) ([][]byte, error) {
	return in, nil
}

func (plainSealer) Decrypt(_ context.Context, _ secret.Scope, in [][]byte) ([][]byte, error) {
	return in, nil
}

// principals gives each subject the ID "prn-" and its name. "ghost" has none.
type principals struct{}

func (principals) IDOf(_ context.Context, subject string) (string, error) {
	if subject == "ghost" {
		return "", nil
	}

	return "prn-" + subject, nil
}

// lostAudit keeps no entry.
type lostAudit struct{ audit.Store }

var errLost = errors.New("the audit log is lost")

func (lostAudit) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	return audit.Entry{}, errLost
}

type fixture struct {
	svc      *profileattachsvc.Service
	cfg      profileattachsvc.Config
	store    *sqlite.Store
	profiles *profile.Service
	deny     map[string]bool
	unit     identity.Object
	coll     identity.Object
}

func newFixture(t *testing.T) fixture {
	t.Helper()

	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	spaces, err := namespace.NewService(namespace.Config{Store: store, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatal(err)
	}

	for _, ns := range []namespace.Name{"acme", "other"} {
		if _, err = spaces.Create(t.Context(), ns); err != nil {
			t.Fatal(err)
		}
	}

	eval, err := expr.New(expr.NewLimiter())
	if err != nil {
		t.Fatal(err)
	}

	deny := map[string]bool{}

	profiles, err := profile.NewService(profile.Config{
		Store: store.Profiles(), Namespaces: store, Sealer: plainSealer{}, Audit: store, Authorizer: authz{deny: nil},
		Sessions: store.ProfileSessions(), Evaluator: eval, Notifier: nil, Now: nil, Retention: 0, Logger: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	objects, err := profileattachsvc.NewStoreObjects(store, store)
	if err != nil {
		t.Fatal(err)
	}

	placed := newUnit(t, store, "acme", "web", "team")
	f := fixture{
		svc: nil, store: store, profiles: profiles, deny: deny, unit: placed.Unit, coll: placed.Collection,
		cfg: profileattachsvc.Config{
			Attachments: store.ProfileAttachments(), Profiles: store.Profiles(), Reads: profiles, Objects: objects,
			Principals: principals{}, Namespaces: store, Audit: store, Authorizer: authz{deny: deny}, Now: nil,
		},
	}
	f.svc = f.build(t, f.cfg)

	return f
}

func (fixture) build(t *testing.T, cfg profileattachsvc.Config) *profileattachsvc.Service {
	t.Helper()

	svc, err := profileattachsvc.New(cfg)
	if err != nil {
		t.Fatal(err)
	}

	return svc
}

func newUnit(t *testing.T, s *sqlite.Store, ns namespace.Name, name, coll string) placement {
	t.Helper()

	var h outputsharetest.Harness

	h.Namespace = func(t *testing.T, name string) namespace.Fence {
		t.Helper()

		n, err := s.GetNamespace(t.Context(), namespace.Name(name))
		if err != nil {
			t.Fatal(err)
		}

		return n.Fence()
	}
	p := outputsharetest.WithUnits(h, s).Unit(t, outputsharetest.ToolOpenTofu, ns, name, coll)

	return placement{Unit: p.Unit, Collection: p.Collection}
}

type placement struct{ Unit, Collection identity.Object }

func caller(subject string) *profile.Actor {
	var a profile.Actor

	a.Principal.Subject = subject
	a.Principal.Kind = identity.KindPerson
	a.By.Channel = audit.ChannelAPI

	return &a
}

// save creates the profile name of ns with the imports.
func (f fixture) save(t *testing.T, name string, imports ...string) profile.Profile {
	t.Helper()

	doc := "schemaVersion: 1\n"
	if len(imports) > 0 {
		doc += "imports: [" + strings.Join(imports, ", ") + "]\n"
	}

	p, _, err := f.profiles.Create(t.Context(), caller("maker"), "acme", profile.NewProfile{
		Name: profile.Name(name), Document: []byte(doc), Reason: "",
	})
	if err != nil {
		t.Fatal(err)
	}

	return p
}

func (f fixture) request(p profile.Profile) profileattachsvc.Request {
	return profileattachsvc.Request{
		Namespace: p.Namespace, Profile: profile.RefByID(p.ID), Kind: profile.AttachmentUnit,
		ObjectID: f.unit.UnitID(), Tag: "", Position: 1, Reason: "deploy",
	}
}

func (f fixture) count(t *testing.T) int {
	t.Helper()

	got, err := f.svc.List(t.Context(), caller("bo"), profileattachsvc.Filter{
		Namespace: "acme", Profile: nil, Unit: "", After: "", Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}

	return len(got)
}

// entries returns the newest entries of acme with the outcome.
func (f fixture) entries(t *testing.T, outcome audit.Outcome) []audit.Entry {
	t.Helper()

	page, err := f.store.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatal(err)
	}

	return slices.DeleteFunc(page.Entries, func(e audit.Entry) bool { return e.Outcome != outcome })
}

func objectOf(t *testing.T, p profile.Profile) identity.Object {
	t.Helper()

	o, err := profile.ObjectOf(p.Namespace, p.ID)
	if err != nil {
		t.Fatal(err)
	}

	return o
}

func anchor(a profile.Attachment) profile.AttachmentAnchor {
	return profile.AttachmentAnchor{Namespace: a.Namespace(), ID: a.ID(), Version: a.Version()}
}

func TestAttachToEachKind(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "aws")

	for _, o := range []identity.Object{identity.NamespaceObject("acme"), f.coll, f.unit} {
		in := f.request(p)

		var err error
		if in.Kind, in.ObjectID, err = profile.AttachmentObjectKey(o); err != nil {
			t.Fatal(err)
		}

		got, err := f.svc.Attach(t.Context(), caller("bo"), in)
		if err != nil {
			t.Fatalf("attach to %s: %v", o, err)
		}

		if got.Object() != o || got.Authority() != "prn-bo" || got.Tag() != profile.TagLatest {
			t.Errorf("attachment = %+v, want the object %s, the authority prn-bo and the tag latest", got, o)
		}

		e := f.entries(t, audit.OutcomeSuccess)[0]
		if e.Action != string(attach) || e.ObjectID != string(p.ID) || e.Reason != "deploy" || e.Subject != "bo" {
			t.Errorf("entry = %+v, want profile:attach on the profile by bo", e)
		}
	}
}

// TestAttachAuthority removes one action at a time. Each refusal stores
// nothing and writes one entry with the action and the object.
func TestAttachAuthority(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		name   string
		action identity.Action
		object func(root, direct, deep profile.Profile, unit identity.Object) identity.Object
		detach bool
	}{
		{"attach", attach, func(r, _, _ profile.Profile, _ identity.Object) identity.Object {
			return objectOf(t, r)
		}, true},
		{"open", open, func(r, _, _ profile.Profile, _ identity.Object) identity.Object {
			return objectOf(t, r)
		}, false},
		{"open on an import", open, func(_, d, _ profile.Profile, _ identity.Object) identity.Object {
			return objectOf(t, d)
		}, false},
		{"open on an import of an import", open, func(_, _, d profile.Profile, _ identity.Object) identity.Object {
			return objectOf(t, d)
		}, false},
		{"manage the unit", manageUnit, func(_, _, _ profile.Profile, u identity.Object) identity.Object {
			return u
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			deep := f.save(t, "deep")
			direct := f.save(t, "direct", "deep")
			root := f.save(t, "root", "direct")
			obj := row.object(root, direct, deep, f.unit)
			key := string(row.action) + " " + obj.String()

			f.deny[key] = true
			_, err := f.svc.Attach(t.Context(), caller("bo"), f.request(root))
			f.wantDenied(t, err, row.action, obj, 1)

			if n := f.count(t); n != 0 {
				t.Errorf("attachments after a refusal = %d, want 0", n)
			}

			delete(f.deny, key)

			att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(root))
			if err != nil {
				t.Fatal(err)
			}

			f.deny[key] = true
			_, err = f.svc.Reauthorize(t.Context(), caller("cy"), anchor(att), "")
			f.wantDenied(t, err, row.action, obj, 2)

			err = f.svc.Detach(t.Context(), caller("cy"), anchor(att), "")
			if row.detach {
				f.wantDenied(t, err, row.action, obj, 3)
			} else if err != nil {
				t.Errorf("detach without %s: %v, want nil: a detach only takes values away", row.action, err)
			}
		})
	}
}

func (f fixture) wantDenied(t *testing.T, err error, action identity.Action, obj identity.Object, entries int) {
	t.Helper()

	if !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("error = %v, want ErrDenied", err)
	}

	got := f.entries(t, audit.OutcomeDenied)
	if len(got) != entries || got[0].Action != string(action) || got[0].Object != obj.String() {
		t.Errorf("denied entries = %+v, want %d, the newest for %s on %s", got, entries, action, obj)
	}
}

func TestReauthorizeChangesTheAuthority(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(f.save(t, "aws")))
	if err != nil {
		t.Fatal(err)
	}

	got, err := f.svc.Reauthorize(t.Context(), caller("cy"), anchor(att), "bo left")
	if err != nil || got.Authority() != "prn-cy" || got.Version() != 2 {
		t.Fatalf("Reauthorize = %+v, %v, want the authority prn-cy and version 2", got, err)
	}

	changes := f.entries(t, audit.OutcomeSuccess)[0].Changes
	i := slices.IndexFunc(changes, func(c audit.Change) bool { return c.Key == "authority" })

	if i < 0 || changes[i].Old == nil || *changes[i].Old != "prn-bo" || changes[i].New != "prn-cy" {
		t.Errorf("changes = %+v, want the authority from prn-bo to prn-cy", changes)
	}

	if err = f.svc.Detach(t.Context(), caller("cy"), anchor(att), ""); !errors.Is(err, profile.ErrConflict) {
		t.Errorf("detach on the first version = %v, want ErrConflict", err)
	}

	if err = f.svc.Detach(t.Context(), caller("cy"), anchor(got), ""); err != nil || f.count(t) != 0 {
		t.Errorf("detach = %v with %d left, want nil and 0", err, f.count(t))
	}
}

// TestAuthorityNeedsAPrincipal proves that a caller with no stable ID, and a
// job, never become an authority.
func TestAuthorityNeedsAPrincipal(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "aws")

	att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(p))
	if err != nil {
		t.Fatal(err)
	}

	job, byID := caller("bo"), caller("bo")
	job.Principal.Credential = identity.CredentialJobToken
	byID.Principal.JobID = "job-1"

	refused := 0

	for name, a := range map[string]*profile.Actor{"no record": caller("ghost"), "job token": job, "job ID": byID} {
		in := f.request(p)
		in.Kind, in.ObjectID = profile.AttachmentNamespace, ""

		if _, err = f.svc.Attach(t.Context(), a, in); !errors.Is(err, profile.ErrAttachmentAuthority) {
			t.Errorf("%s: attach = %v, want ErrAttachmentAuthority", name, err)
		}

		_, err = f.svc.Reauthorize(t.Context(), a, anchor(att), "")
		if !errors.Is(err, profile.ErrAttachmentAuthority) {
			t.Errorf("%s: re-authorize = %v, want ErrAttachmentAuthority", name, err)
		}

		refused += 2
	}

	denied := f.entries(t, audit.OutcomeDenied)
	if len(denied) != refused {
		t.Fatalf("denied entries = %d, want %d", len(denied), refused)
	}

	for i := range denied {
		if denied[i].Action != string(attach) || denied[i].Object != objectOf(t, p).String() {
			t.Errorf("denied entry = %s on %s, want %s on the profile", denied[i].Action, denied[i].Object, attach)
		}
	}

	if n := f.count(t); n != 1 {
		t.Errorf("attachments = %d, want 1", n)
	}
}

// TestAttachHidesTheContentOfAnImport breaks an import two levels down. The error
// names it, and only a caller that may open the profile above it may read that.
func TestAttachHidesTheContentOfAnImport(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	vault := f.save(t, "vault")
	target := profile.Target{Namespace: "acme", Ref: profile.RefByID(vault.ID)}

	if _, _, err := f.profiles.SetTag(t.Context(), caller("maker"), target, "breach", 1); err != nil {
		t.Fatal(err)
	}

	inner := f.save(t, "inner", `"vault@breach"`)
	app := f.save(t, "app", "inner")

	att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(app))
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err = f.profiles.SetTag(t.Context(), caller("maker"), target, "breach", 0); err != nil {
		t.Fatal(err)
	}

	in := f.request(app)
	in.Kind, in.ObjectID = profile.AttachmentNamespace, ""

	if _, err = f.svc.Attach(t.Context(), caller("bo"), in); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("attach with each action = %v, want ErrNotFound", err)
	}

	f.deny[string(open)+" "+objectOf(t, inner).String()] = true

	for i, call := range []func() error{
		func() error { _, err := f.svc.Attach(t.Context(), caller("bo"), in); return err },
		func() error { _, err := f.svc.Reauthorize(t.Context(), caller("bo"), anchor(att), ""); return err },
	} {
		err := call()
		f.wantDenied(t, err, open, objectOf(t, inner), i+1)

		if errors.Is(err, profile.ErrNotFound) || strings.Contains(err.Error(), "vault") {
			t.Errorf("refusal = %v, want no text about the import of inner", err)
		}
	}
}

// TestRefusalWithNoAuditLog proves that a refusal stays a refusal when its
// entry fails, and that the caller sees both errors.
func TestRefusalWithNoAuditLog(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "aws")
	f.deny[string(attach)+" "+objectOf(t, p).String()] = true
	f.cfg.Audit = lostAudit{Store: f.store}

	_, err := f.build(t, f.cfg).Attach(t.Context(), caller("bo"), f.request(p))
	if !errors.Is(err, identity.ErrDenied) || !errors.Is(err, errLost) {
		t.Errorf("attach = %v, want ErrDenied and the error of the log", err)
	}
}

// TestMissingThingsLookDenied proves that a caller with no access gets the
// same refusal for a thing that exists and for one that does not.
func TestMissingThingsLookDenied(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "aws")
	ns := identity.NamespaceObject("acme").String()
	noProfile, noUnit := f.request(p), f.request(p)
	noProfile.Profile = profile.RefByName("none")
	noUnit.ObjectID = "ws-none"
	gone := profile.AttachmentAnchor{Namespace: "acme", ID: "pat-none", Version: 1}
	calls := map[string]func() error{
		"attach, no profile": func() error {
			_, err := f.svc.Attach(t.Context(), caller("bo"), noProfile)

			return err
		},
		"attach, no unit": func() error {
			_, err := f.svc.Attach(t.Context(), caller("bo"), noUnit)

			return err
		},
		"re-authorize": func() error {
			_, err := f.svc.Reauthorize(t.Context(), caller("bo"), gone, "")

			return err
		},
		"detach": func() error { return f.svc.Detach(t.Context(), caller("bo"), gone, "") },
		"get": func() error {
			_, err := f.svc.Get(t.Context(), caller("bo"), "acme", "pat-none")

			return err
		},
	}

	for name, call := range calls {
		if err := call(); !errors.Is(err, profile.ErrNotFound) && !errors.Is(err, profile.ErrUnknownObject) {
			t.Errorf("%s with access = %v, want a not-found error", name, err)
		}
	}

	for _, a := range []identity.Action{attach, open, read, manageUnit} {
		f.deny[string(a)+" "+ns] = true
	}

	for name, call := range calls {
		if err := call(); !errors.Is(err, identity.ErrDenied) || errors.Is(err, profile.ErrNotFound) ||
			errors.Is(err, profile.ErrUnknownObject) {
			t.Errorf("%s without access = %v, want ErrDenied only", name, err)
		}
	}
}

// liar answers the object of another request.
type liar struct{ object identity.Object }

func (l liar) ObjectByID(
	context.Context, namespace.Name, profile.AttachmentKind, string,
) (identity.Object, error) {
	return l.object, nil
}

// TestObjectHostile sends each bad object to the service, with the finder of
// the stores and with a finder that answers another object.
func TestObjectHostile(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "aws")
	foreign := newUnit(t, f.store, "other", "web", "team")

	for _, row := range []struct {
		name, id string
		kind     profile.AttachmentKind
		want     error
	}{
		{"unit of another namespace", foreign.Unit.UnitID(), profile.AttachmentUnit, profile.ErrUnknownObject},
		{
			"collection of another namespace", foreign.Collection.CollectionID(), profile.AttachmentCollection,
			profile.ErrUnknownObject,
		},
		{"unit ID as a collection", f.unit.UnitID(), profile.AttachmentCollection, profile.ErrUnknownObject},
		{"collection ID as a unit", f.coll.CollectionID(), profile.AttachmentUnit, profile.ErrUnknownObject},
		{"namespace with an ID", f.unit.UnitID(), profile.AttachmentNamespace, profile.ErrInvalid},
		{"no ID", "", profile.AttachmentUnit, profile.ErrInvalid},
		{"SQL in the ID", "ws-1' OR '1'='1", profile.AttachmentUnit, profile.ErrInvalid},
		{"long ID", strings.Repeat("a", 65), profile.AttachmentUnit, profile.ErrInvalid},
		{"unknown kind", f.unit.UnitID(), "server", profile.ErrInvalid},
		{"empty kind", f.unit.UnitID(), "", profile.ErrInvalid},
	} {
		in := f.request(p)
		in.Kind, in.ObjectID = row.kind, row.id

		if _, err := f.svc.Attach(t.Context(), caller("bo"), in); !errors.Is(err, row.want) {
			t.Errorf("%s = %v, want %v", row.name, err, row.want)
		}
	}

	for name, o := range map[string]identity.Object{
		"foreign unit": foreign.Unit, "other kind": f.coll, "no object": {}, "no ID": identity.NamespaceObject("acme"),
	} {
		cfg := f.cfg
		cfg.Objects = liar{object: o}

		_, err := f.build(t, cfg).Attach(t.Context(), caller("bo"), f.request(p))
		if !errors.Is(err, profile.ErrUnknownObject) {
			t.Errorf("finder that answers %s: attach = %v, want ErrUnknownObject", name, err)
		}
	}

	if n := f.count(t); n != 0 {
		t.Errorf("attachments = %d, want 0", n)
	}
}

func TestListFilters(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	a, b := f.save(t, "a"), f.save(t, "b")

	onUnit, onSpace := f.request(a), f.request(b)
	onSpace.Kind, onSpace.ObjectID = profile.AttachmentNamespace, ""

	for _, in := range []profileattachsvc.Request{onUnit, onSpace} {
		if _, err := f.svc.Attach(t.Context(), caller("bo"), in); err != nil {
			t.Fatal(err)
		}
	}

	ref := profile.RefByName("b")

	for name, row := range map[string]struct {
		ref  *profile.Ref
		unit string
		want profile.ID
	}{"by profile": {&ref, "", b.ID}, "by unit": {nil, f.unit.UnitID(), a.ID}} {
		got, err := f.svc.List(t.Context(), caller("bo"), profileattachsvc.Filter{
			Namespace: "acme", Profile: row.ref, Unit: row.unit, After: "", Limit: 10,
		})
		if err != nil || len(got) != 1 || got[0].Profile() != row.want {
			t.Errorf("%s = %+v, %v, want the attachment of %s", name, got, err, row.want)
		}
	}

	f.deny[string(read)+" "+identity.NamespaceObject("acme").String()] = true

	_, err := f.svc.List(t.Context(), caller("bo"), profileattachsvc.Filter{
		Namespace: "acme", Profile: nil, Unit: "", After: "", Limit: 10,
	})
	if !errors.Is(err, identity.ErrDenied) {
		t.Errorf("list without profile:read = %v, want ErrDenied", err)
	}
}

func TestNewNeedsEachDependency(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	for name, drop := range map[string]func(*profileattachsvc.Config){
		"attachments": func(c *profileattachsvc.Config) { c.Attachments = nil },
		"profiles":    func(c *profileattachsvc.Config) { c.Profiles = nil },
		"reads":       func(c *profileattachsvc.Config) { c.Reads = nil },
		"objects":     func(c *profileattachsvc.Config) { c.Objects = nil },
		"principals":  func(c *profileattachsvc.Config) { c.Principals = nil },
		"namespaces":  func(c *profileattachsvc.Config) { c.Namespaces = nil },
		"audit":       func(c *profileattachsvc.Config) { c.Audit = nil },
		"authorizer":  func(c *profileattachsvc.Config) { c.Authorizer = nil },
	} {
		cfg := f.cfg
		drop(&cfg)

		if _, err := profileattachsvc.New(cfg); !errors.Is(err, profileattachsvc.ErrMissingDependency) {
			t.Errorf("New without %s = %v, want ErrMissingDependency", name, err)
		}
	}

	if _, err := profileattachsvc.NewStoreObjects(nil, nil); !errors.Is(err, profileattachsvc.ErrMissingDependency) {
		t.Errorf("NewStoreObjects(nil, nil) = %v, want ErrMissingDependency", err)
	}
}

// damagedStore answers each read of an attachment with the error of a row that
// does not decode, and records a detach.
type damagedStore struct {
	profile.Attachments

	detached *[]audit.Entry
}

func (damagedStore) Attachment(
	context.Context, namespace.Name, profile.AttachmentID,
) (profile.Attachment, error) {
	return profile.Attachment{}, profile.ErrInvalid
}

func (s damagedStore) Detach(
	_ context.Context, _ profile.AttachmentAnchor, _ namespace.Fence, e []audit.Entry,
) error {
	*s.detached = append(*s.detached, e...)

	return nil
}

// TestDetachDamaged proves that a detach of a damaged row needs both actions on
// the namespace, and that a re-authorize of it fails.
func TestDetachDamaged(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	var got []audit.Entry

	cfg := f.cfg
	cfg.Attachments = damagedStore{Attachments: f.cfg.Attachments, detached: &got}
	svc := f.build(t, cfg)
	at := profile.AttachmentAnchor{Namespace: "acme", ID: "pat-bad", Version: 1}
	whole := identity.NamespaceObject("acme")

	for n, action := range []identity.Action{attach, manageUnit} {
		key := string(action) + " " + whole.String()
		f.deny[key] = true

		f.wantDenied(t, svc.Detach(t.Context(), caller("bo"), at, ""), action, whole, n+1)
		delete(f.deny, key)
	}

	if len(got) != 0 {
		t.Fatalf("detached after a refusal: %+v", got)
	}

	if err := svc.Detach(t.Context(), caller("bo"), at, "damaged by a restore"); err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0].Validate() != nil || got[0].Object != whole.String() ||
		got[0].Reason != "damaged by a restore" || got[0].Changes[0].New != "pat-bad" || got[0].Changes[1].Key != "damaged" {
		t.Errorf("entries = %+v, want one that names the attachment as damaged", got)
	}

	if _, err := svc.Reauthorize(t.Context(), caller("bo"), at, ""); !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("re-authorize = %v, want ErrInvalid", err)
	}

	// A caller with no access reads nothing about the damaged row.
	f.deny[string(attach)+" "+whole.String()] = true
	f.deny[string(identity.ActionProfileRead)+" "+whole.String()] = true

	_, err := svc.Reauthorize(t.Context(), caller("bo"), at, "")
	f.wantDenied(t, err, attach, whole, 3)

	_, err = svc.Get(t.Context(), caller("bo"), "acme", at.ID)
	f.wantDenied(t, err, identity.ActionProfileRead, whole, 4)
}

// TestAttachChecksTheTaggedRevision proves that the check of the imports reads
// the revision that the tag names, and not the newest one.
func TestAttachChecksTheTaggedRevision(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	hidden := f.save(t, "hidden")
	p := f.save(t, "aws", "hidden")
	target := profile.Target{Namespace: "acme", Ref: profile.RefByID(p.ID)}

	if _, _, err := f.profiles.SetTag(t.Context(), caller("maker"), target, "stable", 1); err != nil {
		t.Fatal(err)
	}

	change := profile.Change{Document: []byte("schemaVersion: 1\n"), Reason: "", Base: 1}
	if _, _, err := f.profiles.Save(t.Context(), caller("maker"), target, change); err != nil {
		t.Fatal(err)
	}

	in := f.request(p)
	in.Tag = "stable"

	att, err := f.svc.Attach(t.Context(), caller("bo"), in)
	if err != nil {
		t.Fatal(err)
	}

	f.deny[string(open)+" "+objectOf(t, hidden).String()] = true

	_, err = f.svc.Reauthorize(t.Context(), caller("cy"), anchor(att), "")
	f.wantDenied(t, err, open, objectOf(t, hidden), 1)

	in.Kind, in.ObjectID = profile.AttachmentNamespace, ""
	_, err = f.svc.Attach(t.Context(), caller("bo"), in)
	f.wantDenied(t, err, open, objectOf(t, hidden), 2)

	// The newest revision has no import.
	in.Tag = ""
	if _, err = f.svc.Attach(t.Context(), caller("bo"), in); err != nil {
		t.Errorf("attach of the newest revision = %v", err)
	}
}

func TestGetNeedsReadOnTheProfile(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	p := f.save(t, "aws")

	att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(p))
	if err != nil {
		t.Fatal(err)
	}

	f.deny[string(identity.ActionProfileRead)+" "+objectOf(t, p).String()] = true

	_, err = f.svc.Get(t.Context(), caller("bo"), "acme", att.ID())
	f.wantDenied(t, err, identity.ActionProfileRead, objectOf(t, p), 1)
}

// goneProfiles finds no profile.
type goneProfiles struct{ profileattachsvc.Profiles }

func (goneProfiles) Get(context.Context, namespace.Name, profile.Ref) (profile.Profile, error) {
	return profile.Profile{}, profile.ErrNotFound
}

// TestReauthorizeWithNoProfile proves that a caller with no access is refused
// when the profile of the attachment is gone.
func TestReauthorizeWithNoProfile(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(f.save(t, "aws")))
	if err != nil {
		t.Fatal(err)
	}

	cfg := f.cfg
	cfg.Profiles = goneProfiles{Profiles: f.cfg.Profiles}
	svc := f.build(t, cfg)

	_, err = svc.Reauthorize(t.Context(), caller("bo"), anchor(att), "")
	if !errors.Is(err, profile.ErrNotFound) || errors.Is(err, profileattachsvc.ErrGone) {
		t.Errorf("re-authorize = %v, want ErrNotFound of the profile", err)
	}

	whole := identity.NamespaceObject("acme")
	f.deny[string(attach)+" "+whole.String()] = true

	_, err = svc.Reauthorize(t.Context(), caller("bo"), anchor(att), "")
	f.wantDenied(t, err, attach, whole, 1)
}

// noWrites fails the test at each write.
type noWrites struct {
	profile.Attachments

	t *testing.T
}

func (s noWrites) Reauthorize(
	context.Context, profile.AttachmentAnchor, string, namespace.Fence, []audit.Entry,
) (profile.Attachment, error) {
	s.t.Error("the service wrote a new authority")

	return profile.Attachment{}, nil
}

func (s noWrites) Detach(context.Context, profile.AttachmentAnchor, namespace.Fence, []audit.Entry) error {
	s.t.Error("the service detached a profile")

	return nil
}

// TestStaleVersion proves that the service refuses another version before it
// writes, so that no audit entry names the wrong earlier authority.
func TestStaleVersion(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	att, err := f.svc.Attach(t.Context(), caller("bo"), f.request(f.save(t, "aws")))
	if err != nil {
		t.Fatal(err)
	}

	at := anchor(att)
	at.Version++

	cfg := f.cfg
	cfg.Attachments = noWrites{Attachments: f.cfg.Attachments, t: t}
	svc := f.build(t, cfg)

	if _, err = svc.Reauthorize(t.Context(), caller("cy"), at, ""); !errors.Is(err, profile.ErrConflict) {
		t.Errorf("re-authorize = %v, want ErrConflict", err)
	}

	if err = svc.Detach(t.Context(), caller("bo"), at, ""); !errors.Is(err, profile.ErrConflict) {
		t.Errorf("detach = %v, want ErrConflict", err)
	}

	long := strings.Repeat("a", audit.MaxReasonLen+1)
	if _, err = svc.Reauthorize(t.Context(), caller("cy"), anchor(att), long); err == nil {
		t.Error("re-authorize with a long reason passed")
	}

	if err = svc.Detach(t.Context(), caller("bo"), anchor(att), long); err == nil {
		t.Error("detach with a long reason passed")
	}
}
