package profile_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	apiprofile "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// oneProfileAuthz allows the subject "admin" every action, and the subject
// "oneprofile" profile:read, profile:write and profile:open on one profile
// object only, as a grant on that profile does. It records each object that
// it checks for oneprofile.
type oneProfileAuthz struct {
	allowed *string
	checked *[]string
}

func (a oneProfileAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if p.Subject == "admin" {
		return nil
	}

	*a.checked = append(*a.checked, obj.String())

	if p.Subject == "oneprofile" && obj.String() == *a.allowed && action != manage {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

func (oneProfileAuthz) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// TestEachProfileRouteResolvesTheProfile proves that each route on one
// profile checks its action on profile/<namespace>/<prf-ID>, by the name, by
// the escaped name and by the ID, and that a list and a create stay on the
// namespace. A refused route writes a denied entry that names the object.
func TestEachProfileRouteResolvesTheProfile(t *testing.T) {
	t.Parallel()

	allowed := ""
	checked := []string{}
	parts := newFixtureParts(t)
	parts.authz = oneProfileAuthz{allowed: &allowed, checked: &checked}
	parts.denied = map[identity.Action]bool{}

	f := buildFixtureOn(
		t,
		parts,
		noMiddleware,
		func(cfg *apiprofile.Config, store *sqlite.Store, ns *namespace.Service) {
			cfg.Audit, cfg.Namespaces = store, ns
		},
	)

	aws := f.create(t, "payments/aws", minimalDoc)
	dev := f.create(t, "dev", minimalDoc)
	allowed = "profile/acme/" + aws.ID

	escaped := base + "/" + url.PathEscape("payments/aws")

	for _, target := range []string{
		escaped, base + "/" + aws.ID, escaped + "/revisions", base + "/" + aws.ID + "/revisions/1",
	} {
		wantCode(t, "read "+target, f.do(t, get("oneprofile", target)), http.StatusOK)
	}

	for _, target := range []string{
		base + "/dev", base + "/" + dev.ID, base + "/dev/revisions", base + "/dev/revisions/1",
		base + "/absent", base,
	} {
		wantCode(t, "read "+target, f.do(t, get("oneprofile", target)), http.StatusForbidden)
	}

	opened := f.do(t, send("oneprofile", http.MethodPost, escaped+"/open", openBody(t)))
	wantCode(t, "open the profile", opened, http.StatusCreated)

	var wire openWire
	if err := json.Unmarshal([]byte(opened.body), &wire); err != nil || wire.SessionID == "" {
		t.Fatalf("open answers %s: %v", opened.body, err)
	}

	wantCode(t, "read the session", f.do(t, get("oneprofile", sessionBase+"/"+wire.SessionID)), http.StatusOK)
	wantCode(t, "open another profile", f.do(t, send("oneprofile", http.MethodPost, base+"/dev/open", openBody(t))),
		http.StatusForbidden)
	wantCode(t, "save the profile", f.do(t, send("oneprofile", http.MethodPost, escaped+"/revisions",
		jsonString(t, map[string]string{"document": minimalDoc})).withHeader("If-Match", aws.ETag)), http.StatusCreated)
	wantCode(t, "delete the profile", f.do(t, send("oneprofile", http.MethodDelete, escaped, "").
		withHeader("If-Match", `"`+aws.ID+`.2"`)), http.StatusForbidden)

	wantCode(t, "create", f.do(t, send("oneprofile", http.MethodPost, base,
		jsonString(t, map[string]string{"name": "new", "document": minimalDoc}))), http.StatusForbidden)

	for _, want := range []string{allowed, "profile/acme/" + dev.ID, "acme"} {
		if !slices.Contains(checked, want) {
			t.Errorf("checked objects %v hold no %q", checked, want)
		}
	}

	denied := deniedObjects(t, f.store)
	// The reads of dev and the refused delete of aws (profile:manage) each
	// name the object of their profile.
	for _, want := range []string{"profile/acme/" + dev.ID, allowed} {
		if !slices.Contains(denied, want) {
			t.Errorf("denied entries name %v, want %s", denied, want)
		}
	}
}

// deniedObjects returns the object of each denied entry of entries.
func deniedObjects(t *testing.T, entries audit.Store) []string {
	t.Helper()

	listing, err := entries.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list entries: %v", err)
	}

	var out []string

	for i := range listing.Entries {
		if listing.Entries[i].Outcome == audit.OutcomeDenied {
			out = append(out, listing.Entries[i].Object)
		}
	}

	return out
}

// TestServiceChecksTheProfileObject proves the check at the point of use: the
// route lets each request through, and the service alone refuses each action
// on a profile that the caller holds no grant on, by the name and by the ID.
func TestServiceChecksTheProfileObject(t *testing.T) {
	t.Parallel()

	allowed := ""
	checked := []string{}

	parts := newFixtureParts(t)
	parts.authz = oneProfileAuthz{allowed: &allowed, checked: &checked}
	parts.denied = map[identity.Action]bool{}

	// The route check of this fixture allows by the action only.
	f := buildFixtureOn(t, parts, noMiddleware, func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
		cfg.Authorizer = testAuthz{deny: map[identity.Action]bool{}}
	})

	aws := f.create(t, "payments/aws", minimalDoc)
	dev := f.create(t, "dev", minimalDoc)
	allowed = "profile/acme/" + aws.ID

	wantCode(t, "read the granted profile", f.do(t, get("oneprofile", base+"/"+aws.ID)), http.StatusOK)

	sessionID := openAs(t, f, "oneprofile", base+"/"+aws.ID+"/open")
	wantCode(t, "read the session", f.do(t, get("oneprofile", sessionBase+"/"+sessionID)), http.StatusOK)

	// The grant moves to another profile: the read of the session checks the
	// profile that the session opened, and the service refuses it.
	allowed = "profile/acme/" + dev.ID
	wantCode(t, "read the session after the grant moved", f.do(t, get("oneprofile", sessionBase+"/"+sessionID)),
		http.StatusForbidden)

	allowed = "profile/acme/" + aws.ID

	// A save that adds an import is a routing change: it needs profile:open
	// on the profile that the save changes, which the grant gives. The new
	// import also needs profile:open on dev, which the grant does not give.
	wantCode(t, "save a new import of a profile with no grant",
		f.do(t, send("oneprofile", http.MethodPost, base+"/"+aws.ID+"/revisions",
			jsonString(t, map[string]string{"document": "schemaVersion: 1\nimports: [dev]\n"})).
			withHeader("If-Match", aws.ETag)), http.StatusForbidden)

	for _, r := range []request{
		get("oneprofile", base+"/dev"),
		get("oneprofile", base+"/"+dev.ID),
		get("oneprofile", base+"/dev/revisions"),
		get("oneprofile", base+"/dev/revisions/1"),
		// A profile that does not exist: the service checks the namespace
		// first, so the caller gets the refusal and not a not found.
		get("oneprofile", base+"/missing"),
		get("oneprofile", base+"/prf-missing"),
		send("oneprofile", http.MethodPost, base+"/dev/open", openBody(t)),
		send("oneprofile", http.MethodPost, base+"/dev/revisions",
			jsonString(t, map[string]string{"document": minimalDoc})).withHeader("If-Match", dev.ETag),
	} {
		wantCode(t, r.method+" "+r.target, f.do(t, r), http.StatusForbidden)
	}
}

// TestOpenChecksEachImport proves that an open checks profile:open on each
// profile that the opened profile imports: a grant on the importer alone
// does not open the values of a profile that the caller holds no grant on.
func TestOpenChecksEachImport(t *testing.T) {
	t.Parallel()

	allowed := ""
	checked := []string{}

	parts := newFixtureParts(t)
	parts.authz = oneProfileAuthz{allowed: &allowed, checked: &checked}
	parts.denied = map[identity.Action]bool{}

	f := buildFixtureOn(t, parts, noMiddleware, nil)

	dev := f.create(t, "dev", "schemaVersion: 1\nvalues:\n  region: eu-west-1\n")
	importer := f.create(t, "importer", "schemaVersion: 1\nimports: [dev]\nvalues:\n  x: 1\n")
	allowed = "profile/acme/" + importer.ID

	wantCode(t, "open the importer", f.do(t, send("oneprofile", http.MethodPost, base+"/importer/open", openBody(t))),
		http.StatusForbidden)

	if !slices.Contains(checked, "profile/acme/"+dev.ID) {
		t.Errorf("checked objects %v hold no import %s", checked, dev.ID)
	}
}

// openAs opens the profile of the open path target as subject and returns
// the session ID.
func openAs(t *testing.T, f fixture, subject, target string) string {
	t.Helper()

	got := f.do(t, send(subject, http.MethodPost, target, openBody(t)))
	if got.code != http.StatusCreated {
		t.Fatalf("open %s as %s: %d %s, want 201", target, subject, got.code, got.body)
	}

	var wire openWire
	if err := json.Unmarshal([]byte(got.body), &wire); err != nil || wire.SessionID == "" {
		t.Fatalf("open answers %s: %v", got.body, err)
	}

	return wire.SessionID
}

// TestTagRoutesCheckTheProfileObject proves that each tag route checks its
// action on profile/<namespace>/<prf-ID>, at the route and again in the
// service. In the mode "service only", the route check allows by the action
// only, so the service alone refuses a tag of a profile with no grant.
func TestTagRoutesCheckTheProfileObject(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"route and service", "service only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			allowed := ""
			checked := []string{}

			parts := newFixtureParts(t)
			parts.authz = oneProfileAuthz{allowed: &allowed, checked: &checked}
			parts.denied = map[identity.Action]bool{}

			f := buildFixtureOn(
				t,
				parts,
				noMiddleware,
				func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
					if mode == "service only" {
						cfg.Authorizer = testAuthz{deny: map[identity.Action]bool{}}
					}
				},
			)

			aws := f.create(t, "payments/aws", minimalDoc)
			f.create(t, "dev", minimalDoc)
			allowed = "profile/acme/" + aws.ID

			escaped := base + "/" + url.PathEscape("payments/aws")
			stable := jsonString(t, map[string]int{"revision": 1})

			wantCode(t, "list the tags", f.do(t, get("oneprofile", escaped+"/tags")), http.StatusOK)
			wantCode(t, "set a tag", f.do(t, send("oneprofile", http.MethodPut, escaped+"/tags/stable", stable)),
				http.StatusOK)
			wantCode(t, "read the tag", f.do(t, get("oneprofile", escaped+"/tags/stable")), http.StatusOK)

			for _, r := range []request{
				get("oneprofile", base+"/dev/tags"),
				get("oneprofile", base+"/dev/tags/latest"),
				send("oneprofile", http.MethodPut, base+"/dev/tags/stable", stable),
				send("oneprofile", http.MethodDelete, base+"/dev/tags/stable", ""),
			} {
				wantCode(t, r.method+" "+r.target, f.do(t, r), http.StatusForbidden)
			}
		})
	}
}

// TestLabelRoutesCheckTheProfileObject proves that each label route on one
// profile checks its action on profile/<namespace>/<prf-ID>, at the route
// and again in the service. In the mode "service only", the route check
// allows by the action only, so the service alone refuses the labels of a
// profile with no grant.
func TestLabelRoutesCheckTheProfileObject(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"route and service", "service only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			allowed := ""
			checked := []string{}

			parts := newFixtureParts(t)
			parts.authz = oneProfileAuthz{allowed: &allowed, checked: &checked}
			parts.denied = map[identity.Action]bool{}

			f := buildFixtureOn(t, parts, noMiddleware,
				func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
					if mode == "service only" {
						cfg.Authorizer = testAuthz{deny: map[identity.Action]bool{}}
					}
				})

			aws := f.create(t, "payments/aws", minimalDoc)
			f.create(t, "dev", minimalDoc)
			allowed = "profile/acme/" + aws.ID

			escaped := base + "/" + url.PathEscape("payments/aws")
			team := `{"labels":{"team":"payments"}}`

			wantCode(t, "label the profile", f.do(t, send("oneprofile", http.MethodPatch,
				escaped+"/labels?reason=owner", team)), http.StatusOK)
			wantCode(t, "read the labels", f.do(t, get("oneprofile", escaped+"/labels")), http.StatusOK)

			for _, r := range []request{
				get("oneprofile", base+"/dev/labels"),
				send("oneprofile", http.MethodPatch, base+"/dev/labels?reason=owner", team),
			} {
				wantCode(t, r.method+" "+r.target, f.do(t, r), http.StatusForbidden)
			}
		})
	}
}

// allOnOneProfileAuthz gives "oneprofile" every action on one profile object
// only, as a grant of the owner role on that profile does.
type allOnOneProfileAuthz struct{ allowed *string }

func (a allOnOneProfileAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if p.Subject == "admin" || p.Subject == "oneprofile" && obj.String() == *a.allowed {
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

func (allOnOneProfileAuthz) ListObjects(
	_ context.Context,
	p identity.Principal,
	_ identity.Action,
) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// allowEachAction allows each action on each object: a route check that lets
// each request through to the service.
type allowEachAction struct{}

func (allowEachAction) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return nil
}

func (allowEachAction) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// TestRollbackAndRetractCheckTheProfileObject proves that a rollback and a
// retract check their action on profile/<namespace>/<prf-ID>, at the route
// and again in the service. In the mode "service only", the route check
// allows by the action only, so the service alone refuses a profile with no
// grant.
func TestRollbackAndRetractCheckTheProfileObject(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"route and service", "service only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			allowed := ""

			parts := newFixtureParts(t)
			parts.authz = allOnOneProfileAuthz{allowed: &allowed}
			parts.denied = map[identity.Action]bool{}

			f := buildFixtureOn(t, parts, noMiddleware,
				func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
					if mode == "service only" {
						cfg.Authorizer = allowEachAction{}
					}
				})

			app := appWithThree(t, f, "payments/aws")
			dev := f.create(t, "dev", minimalDoc)

			aws, err := f.store.Profiles().Get(t.Context(), "acme", profile.RefByName("payments/aws"))
			if err != nil {
				t.Fatalf("get payments/aws: %v", err)
			}

			allowed = "profile/acme/" + string(aws.ID)

			rolled := f.do(t, send("oneprofile", http.MethodPost, app.path+"/rollback",
				`{"revision":1,"reason":"back"}`).withHeader("If-Match", app.etag))
			wantCode(t, "roll back the profile", rolled, http.StatusCreated)

			wantCode(t, "retract a revision of the profile", f.do(t, send("oneprofile", http.MethodPost,
				app.path+"/revisions/2/retract", `{"replacement":1,"reason":"a secret in a plain value"}`).
				withHeader("If-Match", rolled.header.Get("ETag"))), http.StatusOK)

			for _, r := range []request{
				send("oneprofile", http.MethodPost, base+"/dev/rollback", `{"revision":1,"reason":"back"}`).
					withHeader("If-Match", dev.ETag),
				send("oneprofile", http.MethodPost, base+"/dev/revisions/1/retract",
					`{"replacement":0,"reason":"r"}`).withHeader("If-Match", dev.ETag),
			} {
				wantCode(t, r.method+" "+r.target, f.do(t, r), http.StatusForbidden)
			}
		})
	}
}

// TestDiffChecksTheProfileObject proves that the diff route checks
// profile:read on profile/<namespace>/<prf-ID>, at the route and again in
// the service, which reads each side. In the mode "service only", the route
// check lets each request through, so the service alone refuses a profile
// with no grant.
func TestDiffChecksTheProfileObject(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"route and service", "service only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			allowed := ""

			parts := newFixtureParts(t)
			parts.authz = allOnOneProfileAuthz{allowed: &allowed}
			parts.denied = map[identity.Action]bool{}

			f := buildFixtureOn(t, parts, noMiddleware,
				func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
					if mode == "service only" {
						cfg.Authorizer = allowEachAction{}
					}
				})

			app := appWithThree(t, f, "payments/aws")
			appWithThreeNamed(t, f, "dev")

			aws, err := f.store.Profiles().Get(t.Context(), "acme", profile.RefByName("payments/aws"))
			if err != nil {
				t.Fatalf("get payments/aws: %v", err)
			}

			allowed = "profile/acme/" + string(aws.ID)

			wantCode(t, "diff the profile", f.do(t, get("oneprofile", app.path+"/diff?from=1&to=2")), http.StatusOK)
			wantCode(t, "diff another profile", f.do(t, get("oneprofile", base+"/dev/diff?from=1&to=2")),
				http.StatusForbidden)
			wantCode(t, "diff the profile with another profile", f.do(t, get("oneprofile",
				app.path+"/diff?from=1&toProfile=dev&to=1")), http.StatusForbidden)
		})
	}
}

// appWithThreeNamed makes the profile name with two revisions, as admin.
func appWithThreeNamed(t *testing.T, f fixture, name string) {
	t.Helper()

	p := f.create(t, name, minimalDoc)
	got := f.do(t, send("admin", http.MethodPost, base+"/"+url.PathEscape(name)+"/revisions",
		jsonString(t, map[string]string{"document": plainDoc})).withHeader("If-Match", p.ETag))
	wantCode(t, "save revision 2 of "+name, got, http.StatusCreated)
}

// openOnOneProfileAuthz gives "oneprofile" profile:read on each profile and
// profile:open on one profile object only.
type openOnOneProfileAuthz struct{ allowed *string }

func (a openOnOneProfileAuthz) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	switch {
	case p.Subject == "admin":
		return nil
	case p.Subject == "oneprofile" && action == read:
		return nil
	case p.Subject == "oneprofile" && action == open && obj.String() == *a.allowed:
		return nil
	}

	return fmt.Errorf("%w: %s may not %s on %q", identity.ErrDenied, p.Subject, action, obj.String())
}

func (openOnOneProfileAuthz) ListObjects(
	_ context.Context,
	p identity.Principal,
	_ identity.Action,
) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// TestDiffComparesOnlyWithOpenOnBothSides gives the caller profile:read on
// each profile and profile:open on app only. The handler compares the
// secrets of app with itself, and answers present for app with copy in each
// order: each side needs profile:open.
func TestDiffComparesOnlyWithOpenOnBothSides(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"handler and service", "handler only"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			diffWithOpenOnOneSide(t, mode)
		})
	}
}

// diffWithOpenOnOneSide runs TestDiffComparesOnlyWithOpenOnBothSides. In the
// mode "handler only", the diff service compares for each caller, so the
// check of the handler alone answers present.
func diffWithOpenOnOneSide(t *testing.T, mode string) {
	t.Helper()

	allowed := ""

	parts := newFixtureParts(t)
	parts.authz = openOnOneProfileAuthz{allowed: &allowed}
	parts.denied = map[identity.Action]bool{}

	f := buildFixtureOn(t, parts, noMiddleware, func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
		cfg.Authorizer = openOnOneProfileAuthz{allowed: &allowed}

		if mode == "handler only" {
			cfg.Diffs = forgetfulDiffs{next: cfg.Diffs}
		}
	})

	app := f.create(t, "app", secretDoc)
	f.create(t, "copy", secretDoc)
	got := f.do(t, send("admin", http.MethodPost, base+"/app/revisions",
		jsonString(t, map[string]string{"document": secretDoc})).withHeader("If-Match", app.ETag))
	wantCode(t, "save revision 2 of app", got, http.StatusCreated)

	allowed = "profile/acme/" + app.ID

	for _, tc := range []struct{ name, target, want string }{
		{"app with itself", base + "/app/diff?from=1&to=2", `{"path":"db.password","change":"unchanged"}`},
		{"app with copy", base + "/app/diff?from=1&toProfile=copy&to=1", `{"path":"db.password","change":"present"}`},
		{"copy with app", base + "/copy/diff?from=1&toProfile=app&to=1", `{"path":"db.password","change":"present"}`},
	} {
		got := f.do(t, get("oneprofile", tc.target))
		if got.code != http.StatusOK || !strings.Contains(got.body, tc.want) {
			t.Errorf("%s = %d %s, want %s", tc.name, got.code, got.body, tc.want)
		}
	}
}
