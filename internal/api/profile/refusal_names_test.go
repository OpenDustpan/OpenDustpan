package profile_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	apiprofile "opendustpan.org/opendustpan/internal/api/profile"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

const unitOutputs = identity.ActionUnitReadOutputs

// holder returns a token that holds actions on each object. The token is the list of
// the actions.
func holder(actions ...identity.Action) string {
	parts := make([]string, 0, len(actions))
	for _, a := range actions {
		parts = append(parts, string(a))
	}

	return strings.Join(parts, ",")
}

// holderAuth authenticates each token of holder and allows the actions in it.
type holderAuth struct{}

func (holderAuth) AuthenticateToken(_ context.Context, token string) (identity.Principal, error) {
	return identity.Principal{
		Subject: token, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}, nil
}

func (holderAuth) Authorize(
	_ context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if slices.Contains(strings.Split(p.Subject, ","), string(action)) {
		return nil
	}

	return &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj}
}

func (holderAuth) ListObjects(_ context.Context, p identity.Principal, _ identity.Action) (identity.Scope, error) {
	return identity.AdminScope(p), nil
}

// editedStore is a store that a test edits below the service, as an earlier version
// or a write at the same time does.
type editedStore struct {
	profile.Store

	// edit changes the text of each revision that the service reads, or is nil.
	edit func(number int, text string) string
	// race is the answer to each create and save, or nil for a real write.
	race error
	// noReferrers hides the profiles that read a profile from the check of the service.
	noReferrers bool
}

func (s *editedStore) Referrers(
	ctx context.Context, ns namespace.Name, id profile.ID,
) ([]profile.Referrer, error) {
	if s.noReferrers {
		return nil, nil
	}

	return s.Store.Referrers(ctx, ns, id)
}

func (s *editedStore) Revision(
	ctx context.Context, ns namespace.Name, id profile.ID, at profile.At,
) (profile.Revision, error) {
	r, err := s.Store.Revision(ctx, ns, id, at)
	if err != nil || s.edit == nil {
		return r, err
	}

	r.Document = []byte(s.edit(r.Number, string(r.Document)))

	return r, nil
}

func (s *editedStore) Create(
	ctx context.Context, p profile.Profile, r profile.Revision, fence namespace.Fence, e []audit.Entry,
) (profile.Profile, error) {
	if s.race != nil {
		return profile.Profile{}, s.race
	}

	return s.Store.Create(ctx, p, r, fence, e)
}

func (s *editedStore) Save(
	ctx context.Context, at profile.Anchor, r profile.Revision, fence namespace.Fence, e []audit.Entry,
) (profile.Profile, error) {
	if s.race != nil {
		return profile.Profile{}, s.race
	}

	return s.Store.Save(ctx, at, r, fence, e)
}

// everyUnit finds a unit for each reference: its stable ID is fixed.
type everyUnit struct{}

func (everyUnit) Unit(_ context.Context, ref identity.Object) (identity.Object, error) {
	return ref.WithUnitID("unt-0123456789abcdef"), nil
}

func (everyUnit) StoredUnit(_ context.Context, stored identity.Object) (identity.Object, error) {
	return stored, nil
}

// refusalFixture is a handler whose callers hold the actions of their token, over a
// store that the test can edit.
type refusalFixture struct {
	fixture

	edited *editedStore
}

func newRefusalFixture(t *testing.T) refusalFixture {
	t.Helper()

	return newRefusalFixtureOn(t, newFixtureParts(t))
}

// newRefusalFixtureOn is newRefusalFixture over the store and the secrets of parts.
func newRefusalFixtureOn(t *testing.T, parts fixtureParts) refusalFixture {
	t.Helper()

	parts.authz = holderAuth{}

	edited := &editedStore{Store: parts.store.Profiles(), edit: nil, race: nil, noReferrers: false}

	svc, err := profile.NewService(profile.Config{
		Store: edited, Namespaces: parts.store, Sealer: parts.secrets, Audit: parts.store, Authorizer: holderAuth{},
		Sessions: parts.store.ProfileSessions(), Evaluator: testEvaluator(t), Notifier: nil, Now: nil, Retention: 0,
		Logger: nil,
	}, profile.WithUnits(everyUnit{}))
	if err != nil {
		t.Fatalf("profile service: %v", err)
	}

	f := buildFixtureOn(t, parts, keyMiddleware,
		func(cfg *apiprofile.Config, _ *sqlite.Store, _ *namespace.Service) {
			cfg.Profiles, cfg.Authenticator = svc, holderAuth{}
			cfg.Attachments = testAttachments(t, parts.store, parts.store, svc, holderAuth{})
		})

	return refusalFixture{fixture: f, edited: edited}
}

// everything is the token of a caller with each action of a profile and of a source.
func everything() string { return holder(read, write, open, manage, unitOutputs) }

// post sends a write that must succeed, as a caller with each action.
func (f refusalFixture) post(t *testing.T, method, path string, body map[string]any, etag string) response {
	t.Helper()

	r := send(everything(), method, path, jsonString(t, body))
	if etag != "" {
		r = r.withHeader("If-Match", etag)
	}

	got := f.do(t, r)
	if got.code >= http.StatusBadRequest {
		t.Fatalf("%s %s = %d %s", method, path, got.code, got.body)
	}

	return got
}

// stored creates the profile name with the document first and one more revision for
// each later document.
func (f refusalFixture) stored(t *testing.T, name, first string, later ...string) profileWire {
	t.Helper()

	var p profileWire

	got := f.post(t, http.MethodPost, base, map[string]any{"name": name, "document": first}, "")
	if err := json.Unmarshal([]byte(got.body), &p); err != nil {
		t.Fatalf("decode create: %v", err)
	}

	for _, doc := range later {
		got = f.post(t, http.MethodPost, base+"/"+p.ID+"/revisions", map[string]any{"document": doc}, p.ETag)
		p.ETag = got.header.Get("ETag")
	}

	return p
}

// Documents whose stored text has a name that starts with "hidden".
const (
	hiddenLogin = "schemaVersion: 1\nproviders:\n  hidden-login: { use: login/x }\n"
	hiddenFlag  = "schemaVersion: 1\nproviders:\n  hidden-login: { use: login/x, allowUntrustedPreviews: true }\n"
	hiddenUnit  = "schemaVersion: 1\nproviders:\n  hidden-block: { use: outputs/opendustpan, with: { units: " +
		"{ core: { unit: \"opentofu:acme/hidden-unit\", outputs: [a] } } } }\n"
	goodInput = "schemaVersion: 1\nproviders:\n  p: { use: login/x, allowUntrustedPreviews: true, " +
		"with: { a: \"${ values.a }\" } }\nvalues:\n  a: 1\n"
	brokenText = "schemaVersion: 1\nvalues:\n  hidden-key: { $bogus: 1 }\n"
)

// breakText returns an edit that gives revision number a text that does not parse.
func breakText(number int) func(int, string) string {
	return func(n int, text string) string {
		if n == number {
			return brokenText
		}

		return text
	}
}

// breakInput returns the text of a revision whose login block with a flag reads a
// value that the document does not hold.
func breakInput(_ int, text string) string {
	return strings.ReplaceAll(text, "${ values.a }", "${ values.hidden }")
}

// refusalCase is a write that the server refuses with a text that has a stored name.
type refusalCase struct {
	// route is the method and the path of the route table.
	route string
	// actions are what the caller holds, without profile:read.
	actions []identity.Action
	// call prepares the state and returns the refused request, with no token.
	call func(t *testing.T, f refusalFixture) request
	code int
	// errorCode is the code of the catalog.
	errorCode string
	// names are the names in the answer to a caller with profile:read.
	names []string
	// oneAnswer says that a caller with no profile:read gets 403 access.denied for
	// each cause, so that the answer does not show if a profile exists.
	oneAnswer bool
}

const (
	createRoute   = "POST /profiles"
	saveRoute     = "POST /profiles/{profile}/revisions"
	rollbackRoute = "POST /profiles/{profile}/rollback"
	tagRoute      = "PUT /profiles/{profile}/tags/{tag}"
	retractRoute  = "POST /profiles/{profile}/revisions/{revision}/retract"
	deleteRoute   = "DELETE /profiles/{profile}"
	restoreRoute  = "POST /profiles/{profile}/restore"
)

// saveOf returns a save of doc on the profile app, whose text is stored.
func saveOf(doc, stored string) func(*testing.T, refusalFixture) request {
	return func(t *testing.T, f refusalFixture) request {
		t.Helper()

		p := f.stored(t, "app", stored)

		return send("", http.MethodPost, base+"/"+p.ID+"/revisions", jsonString(t, map[string]string{"document": doc})).
			withHeader("If-Match", p.ETag)
	}
}

// rollbackOf returns a rollback to revision 1 of the profile app, whose text is
// target. Revision 2 has the smallest text.
func rollbackOf(target string) func(*testing.T, refusalFixture) request {
	return func(t *testing.T, f refusalFixture) request {
		t.Helper()

		p := f.stored(t, "app", target, minimalDoc)

		return send("", http.MethodPost, base+"/"+p.ID+"/rollback", `{"revision":1}`).withHeader("If-Match", p.ETag)
	}
}

// tagOf returns a move of the tag stable from revision 1 to revision 2 of the profile
// app, whose text is target. Revision 1 has the smallest text.
func tagOf(target string) func(*testing.T, refusalFixture) request {
	return func(t *testing.T, f refusalFixture) request {
		t.Helper()

		path := base + "/" + f.stored(t, "app", minimalDoc, target).ID + "/tags/stable"
		f.post(t, http.MethodPut, path, map[string]any{"revision": 1}, "")

		return send("", http.MethodPut, path, `{"revision":2}`)
	}
}

// retractOf returns a retract of revision 2 of the profile app. The tag stable
// moves from revision 2 to revision 1, whose text is target.
func retractOf(target string) func(*testing.T, refusalFixture) request {
	return func(t *testing.T, f refusalFixture) request {
		t.Helper()

		path := base + "/" + f.stored(t, "app", target, minimalDoc, plainDoc).ID
		f.post(t, http.MethodPut, path+"/tags/stable", map[string]any{"revision": 2}, "")

		return send("", http.MethodPost, path+"/revisions/2/retract", `{"replacement":1,"reason":"r"}`)
	}
}

// edited returns call with an edit of the stored texts after the setup.
func edited(
	edit func(int, string) string, call func(*testing.T, refusalFixture) request,
) func(*testing.T, refusalFixture) request {
	return func(t *testing.T, f refusalFixture) request {
		t.Helper()

		r := call(t, f)
		f.edited.edit = edit

		return r
	}
}

// raced returns call with a store that refuses each write after the setup, because a
// profile that the document reads is gone.
func raced(call func(*testing.T, refusalFixture) request) func(*testing.T, refusalFixture) request {
	return func(t *testing.T, f refusalFixture) request {
		t.Helper()

		r := call(t, f)
		f.edited.race = fmt.Errorf("%w: read prf-hidden names no live profile of the namespace", profile.ErrInvalid)

		return r
	}
}

// deepImport makes a chain of imports that is too deep for a new profile that imports
// the profile top, and returns the create of that profile.
func deepImport(t *testing.T, f refusalFixture) request {
	t.Helper()

	f.stored(t, "hidden-0", minimalDoc)

	for i := 1; i < profile.MaxOpenDepth; i++ {
		f.stored(t, fmt.Sprintf("hidden-%d", i), fmt.Sprintf("schemaVersion: 1\nimports: [hidden-%d]\n", i-1))
	}

	f.stored(t, "top", fmt.Sprintf("schemaVersion: 1\nimports: [hidden-%d]\n", profile.MaxOpenDepth-1))

	return send("", http.MethodPost, base, jsonString(t, map[string]string{
		"name": "app", "document": "schemaVersion: 1\nimports: [top]\n",
	}))
}

// saveCycle returns the save of a profile whose new import reads it again through the
// profile hidden-mid.
func saveCycle(t *testing.T, f refusalFixture) request {
	t.Helper()

	p := f.stored(t, "app", minimalDoc)
	f.stored(t, "hidden-mid", "schemaVersion: 1\nimports: [app]\n")
	f.stored(t, "top", "schemaVersion: 1\nimports: [hidden-mid]\n")

	return send("", http.MethodPost, base+"/"+p.ID+"/revisions",
		`{"document":"schemaVersion: 1\nimports: [top]\n"}`).withHeader("If-Match", p.ETag)
}

// rollbackReadGone returns the rollback to a revision that imports a deleted profile.
func rollbackReadGone(t *testing.T, f refusalFixture) request {
	t.Helper()

	gone := f.stored(t, "hidden-gone", minimalDoc)
	r := rollbackOf("schemaVersion: 1\nimports: [hidden-gone]\n")(t, f)
	f.restoreOf(t, gone)

	return r
}

// deleteInUse returns the delete of a profile that the profile hidden-user imports.
func deleteInUse(t *testing.T, f refusalFixture) request {
	t.Helper()

	p := f.stored(t, "app", minimalDoc)
	f.stored(t, "hidden-user", "schemaVersion: 1\nimports: [app]\n")

	return send("", http.MethodDelete, base+"/"+p.ID, "")
}

// deleteInUseLate is deleteInUse with an import that comes after the check of the
// service, so the store refuses the delete.
func deleteInUseLate(t *testing.T, f refusalFixture) request {
	t.Helper()

	r := deleteInUse(t, f)
	f.edited.noReferrers = true

	return r
}

// restoreOf deletes the profile p and returns its restore.
func (f refusalFixture) restoreOf(t *testing.T, p profileWire) request {
	t.Helper()

	f.post(t, http.MethodDelete, base+"/"+p.ID, map[string]any{}, "")

	return send("", http.MethodPost, base+"/"+p.ID+"/restore", "{}")
}

func restoreNameInUse(t *testing.T, f refusalFixture) request {
	t.Helper()

	r := f.restoreOf(t, f.stored(t, "hidden-app", minimalDoc))
	f.stored(t, "hidden-app", minimalDoc)

	return r
}

func restoreWithReadGone(t *testing.T, f refusalFixture) request {
	t.Helper()

	gone := f.stored(t, "gone", minimalDoc)
	r := f.restoreOf(t, f.stored(t, "app", "schemaVersion: 1\nimports: [gone]\n"))
	f.restoreOf(t, gone)

	return r
}

// refusalCases returns each refusal of a write whose text can have a name that the
// caller did not send.
func refusalCases() map[string]refusalCase {
	const (
		openCode   = errcode.ProfileRoutingChangeNeedsOpen
		manageCode = errcode.ProfileFlagChangeNeedsManage
		invalid    = errcode.ProfileInvalid
	)

	writer, opener := []identity.Action{write}, []identity.Action{write, open}
	manager, all := []identity.Action{manage}, []identity.Action{write, open, manage}
	login, key, input := []string{"providers.hidden-login"}, []string{"hidden-key"}, []string{"values.hidden"}

	cases := map[string]refusalCase{
		"create, a deep import": {
			createRoute,
			opener,
			deepImport,
			http.StatusUnprocessableEntity,
			errcode.ProfileLimit,
			[]string{"hidden-0"},
			false,
		},
		"create, a read that is gone": {
			createRoute, writer, raced(func(t *testing.T, _ refusalFixture) request {
				t.Helper()

				return send("", http.MethodPost, base, `{"name":"app","document":"schemaVersion: 1\n"}`)
			}), http.StatusBadRequest, invalid, []string{"prf-hidden"}, false,
		},
		"save, routing": {
			saveRoute, writer, saveOf(minimalDoc, hiddenLogin), http.StatusForbidden, openCode, login, false,
		},
		"save, a flag": {
			saveRoute, opener, saveOf(minimalDoc, hiddenFlag), http.StatusForbidden, manageCode, login, false,
		},
		"save, the stored text": {
			saveRoute,
			all,
			edited(breakText(1), saveOf(minimalDoc, minimalDoc)),
			http.StatusBadRequest,
			invalid,
			key,
			false,
		},
		"save, a cycle": {
			saveRoute, opener, saveCycle, http.StatusUnprocessableEntity, errcode.ProfileImportCycle,
			[]string{"hidden-mid"},
			false,
		},
		"rollback, a read that is gone": {
			rollbackRoute, writer, rollbackReadGone, http.StatusBadRequest, invalid, []string{"hidden-gone"}, true,
		},
		"save, a read that is gone": {
			saveRoute, writer, raced(saveOf(plainDoc, minimalDoc)), http.StatusBadRequest, invalid,
			[]string{"prf-hidden"},
			false,
		},
		"rollback, routing": {
			rollbackRoute, writer, rollbackOf(hiddenLogin), http.StatusForbidden, openCode, login, false,
		},
		"rollback, a flag": {
			rollbackRoute, opener, rollbackOf(hiddenFlag), http.StatusForbidden, manageCode, login, false,
		},
		"rollback, the stored text": {
			rollbackRoute, all, edited(breakText(1), rollbackOf(minimalDoc)),
			http.StatusBadRequest, invalid, key, false,
		},
		"rollback, an input": {
			rollbackRoute, all, edited(breakInput, rollbackOf(goodInput)),
			http.StatusBadRequest, invalid, input, false,
		},
		"rollback, a source": {
			rollbackRoute, all, rollbackOf(hiddenUnit), http.StatusForbidden, errcode.AccessDenied,
			[]string{"providers.hidden-block.with.units.core"},
			false,
		},
		"tag, routing": {
			tagRoute, writer, tagOf(hiddenLogin), http.StatusForbidden, openCode, login, false,
		},
		"tag, a flag": {
			tagRoute, opener, tagOf(hiddenFlag), http.StatusForbidden, manageCode, login, false,
		},
		"tag, the stored text before": {
			tagRoute,
			all,
			edited(breakText(1), tagOf(minimalDoc)),
			http.StatusBadRequest,
			invalid,
			key,
			false,
		},
		"tag, the stored text after": {
			tagRoute,
			all,
			edited(breakText(2), tagOf(minimalDoc)),
			http.StatusBadRequest,
			invalid,
			key,
			false,
		},
		"tag, an input": {
			tagRoute,
			all,
			edited(breakInput, tagOf(goodInput)),
			http.StatusBadRequest,
			invalid,
			input,
			false,
		},
		"retract, routing": {
			retractRoute,
			manager,
			retractOf(hiddenLogin),
			http.StatusForbidden,
			openCode,
			login,
			false,
		},
		"retract, the stored text": {
			retractRoute, all, edited(breakText(1), retractOf(minimalDoc)),
			http.StatusBadRequest, invalid, key, false,
		},
		"retract, an input": {
			retractRoute, all, edited(breakInput, retractOf(goodInput)),
			http.StatusBadRequest, invalid, input, false,
		},
		"delete, in use": {
			deleteRoute,
			manager,
			deleteInUse,
			http.StatusConflict,
			errcode.ProfileInUse,
			[]string{"hidden-user"},
			false,
		},
		"delete, in use since the check": {
			deleteRoute,
			manager,
			deleteInUseLate,
			http.StatusConflict,
			errcode.ProfileInUse,
			[]string{"hidden-user"},
			false,
		},
		"restore, the name is in use": {
			restoreRoute, manager, restoreNameInUse, http.StatusConflict, errcode.ProfileConflict,
			[]string{"hidden-app", "in use by profile prf-"},
			false,
		},
		"restore, a read that is gone": {
			restoreRoute, manager, restoreWithReadGone, http.StatusConflict, errcode.ProfileConflict,
			[]string{"the profile reads prf-"},
			false,
		},
	}

	maps.Copy(cases, storedTextCases())

	return cases
}

// storedTextCases returns the refusals of a rollback to a text of an older server. The
// text parses, but the server cannot store it as a new revision.
func storedTextCases() map[string]refusalCase {
	all := []identity.Action{write, open, manage, unitOutputs}

	// oneText returns an edit that gives revision 1 the text.
	oneText := func(text string) func(int, string) string {
		return func(n int, stored string) string {
			if n == 1 {
				return text
			}

			return stored
		}
	}

	// The block has no ID, and the ID that the server adds makes the text too large.
	large := "schemaVersion: 1\nproviders:\n  hidden-login: { use: login/x }\n#"
	large += strings.Repeat("x", profile.MaxDocumentBytes-len(large))

	return map[string]refusalCase{
		"rollback, the size": {
			rollbackRoute, all, edited(oneText(large), rollbackOf(minimalDoc)),
			http.StatusUnprocessableEntity, errcode.ProfileLimit,
			[]string{"the limit is 262144"},
			false,
		},
		"rollback, a sealed value": {
			rollbackRoute, all,
			edited(oneText("schemaVersion: 1\nvalues:\n  hidden-key: { $sealed: AAAA }\n"), rollbackOf(minimalDoc)),
			http.StatusBadRequest, errcode.ProfileInvalid,
			[]string{"$sealed"},
			false,
		},
		"rollback, no stored source": {
			rollbackRoute, all, edited(oneText(hiddenUnit), rollbackOf(minimalDoc)),
			http.StatusBadRequest, errcode.ProfileInvalid,
			[]string{"outputs/opendustpan"},
			false,
		},
	}
}

// answerWire is the part of an error answer that the test reads.
type answerWire struct {
	Message   string `json:"message"`
	ErrorCode string `json:"errorCode"`
}

func decodeAnswer(t *testing.T, got response) answerWire {
	t.Helper()

	var a answerWire
	if err := json.Unmarshal([]byte(got.body), &a); err != nil {
		t.Fatalf("decode the answer %q: %v", got.body, err)
	}

	return a
}

// refusedAs sends the refused request of tc to a new server as a caller with actions,
// and checks the status and the code.
func (tc refusalCase) refusedAs(t *testing.T, actions []identity.Action) string {
	t.Helper()

	f := newRefusalFixture(t)
	r := tc.call(t, f)
	r.token = holder(actions...)

	got := f.do(t, r)

	a := decodeAnswer(t, got)
	if got.code != tc.code || a.ErrorCode != tc.errorCode {
		t.Errorf("answer to %v = %d %s, want %d %s", actions, got.code, got.body, tc.code, tc.errorCode)
	}

	return a.Message
}

// TestRefusalNamesNeedRead sends each refused write as a caller with profile:read and
// as one without it. The status and the code are the same. Only the first gets the
// stored names, and the second gets the action that shows them.
func TestRefusalNamesNeedRead(t *testing.T) {
	t.Parallel()

	for name, tc := range refusalCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			named := tc.refusedAs(t, append([]identity.Action{read}, tc.actions...))
			missing := func(n string) bool { return !strings.Contains(named, n) }

			if slices.ContainsFunc(tc.names, missing) || strings.Contains(named, "leaves out names") {
				t.Errorf("message with profile:read = %q, want the names %q in it", named, tc.names)
			}

			if tc.oneAnswer {
				tc.code, tc.errorCode = http.StatusForbidden, errcode.AccessDenied
			}

			bare := tc.refusedAs(t, tc.actions)
			hasName := func(n string) bool { return strings.Contains(bare, n) }

			if hasName("hidden") || slices.ContainsFunc(tc.names, hasName) {
				t.Errorf("message with no profile:read = %q, want no stored name", bare)
			}

			if !strings.Contains(bare, "leaves out names, because they need the action profile:read") {
				t.Errorf("message with no profile:read = %q, want the action that shows the names", bare)
			}
		})
	}
}

// TestCreateRefusalNamesTheSentText creates a profile with a login block as a caller
// with profile:write only. The refusal names the block: the caller sent it, and the
// profile has no stored text.
func TestCreateRefusalNamesTheSentText(t *testing.T) {
	t.Parallel()

	f := newRefusalFixture(t)

	got := f.do(t, send(holder(write), http.MethodPost, base,
		jsonString(t, map[string]string{"name": "app", "document": hiddenLogin})))
	if got.code != http.StatusForbidden || !strings.Contains(got.body, "providers.hidden-login") {
		t.Errorf("create = %d %s, want 403 with the name of the block", got.code, got.body)
	}
}

// TestSaveRefusalNamesTheSentText saves a login block with a flag whose input the
// document does not hold, as a caller with no profile:read. The refusal names the
// input: it is in the text that the caller sent.
func TestSaveRefusalNamesTheSentText(t *testing.T) {
	t.Parallel()

	f := newRefusalFixture(t)
	r := saveOf(breakInput(1, goodInput), minimalDoc)(t, f)
	r.token = holder(write, open, manage)

	got := f.do(t, r)
	if got.code != http.StatusBadRequest || !strings.Contains(got.body, "values.hidden") {
		t.Errorf("save = %d %s, want 400 with the name of the input", got.code, got.body)
	}
}

// TestHiddenRefusalKeepsItsClass refuses a save with an error of two classes. A caller
// with profile:read and one without it get the same status and the same code.
func TestHiddenRefusalKeepsItsClass(t *testing.T) {
	t.Parallel()

	for _, class := range []error{
		profile.ErrProvider, profile.ErrNeverStore, profile.ErrFinal, profile.ErrReference, profile.ErrImportCycle,
		profile.ErrInUse, profile.ErrUnknownObject, profile.ErrSchemaVersion, profile.ErrLimit,
	} {
		t.Run(class.Error(), func(t *testing.T) {
			t.Parallel()

			f := newRefusalFixture(t)
			r := saveOf(plainDoc, minimalDoc)(t, f)
			f.edited.race = fmt.Errorf("%w: %w: hidden-name", profile.ErrInvalid, class)

			answers := make([]response, 0, 2)

			for _, token := range []string{holder(read, write), holder(write)} {
				r.token = token
				answers = append(answers, f.do(t, r))
			}

			named, bare := decodeAnswer(t, answers[0]), decodeAnswer(t, answers[1])
			if answers[0].code != answers[1].code || named.ErrorCode != bare.ErrorCode ||
				strings.Contains(bare.Message, "hidden") {
				t.Errorf("answers = %+v and %+v, want one status and code, and no name in the second", named, bare)
			}
		})
	}
}

// TestAttachNamesNoImportWithoutOpen attaches a profile that imports another one, and
// re-authorizes the attachment, as a caller with no profile:open. The answer must not
// name the import: the server checks the profile before it reads the document.
func TestAttachNamesNoImportWithoutOpen(t *testing.T) {
	t.Parallel()

	f := newRefusalFixture(t)
	f.stored(t, "hidden-base", minimalDoc)
	f.stored(t, "app", "schemaVersion: 1\nimports: [hidden-base]\n")

	attacher := []identity.Action{identity.ActionProfileAttach, identity.ActionUnitManage}
	body := attachJSON(t, "app", "namespace", "", 1)

	made := f.do(t, send(holder(append([]identity.Action{open}, attacher...)...), http.MethodPost, attachBase, body))
	a := decode[attachmentWire](t, made, http.StatusCreated)

	// The stored import has a name that no profile has, so the read of it fails with
	// that name.
	f.edited.edit = func(_ int, text string) string { return strings.ReplaceAll(text, "hidden-base", "hidden-gone") }

	if got := f.do(t, send(everything()+","+holder(attacher...), http.MethodPost, attachBase, body)); !strings.Contains(
		got.body, "hidden-gone",
	) {
		t.Fatalf("attach with profile:open = %d %s, want the name of the import", got.code, got.body)
	}

	for name, r := range map[string]request{
		"attach": send(holder(attacher...), http.MethodPost, attachBase, body),
		"reauthorize": send(holder(attacher...), http.MethodPost, attachBase+"/"+a.ID+"/reauthorize", "").
			withHeader("If-Match", a.ETag),
	} {
		if got := f.do(t, r); got.code != http.StatusForbidden || strings.Contains(got.body, "hidden") {
			t.Errorf("%s with no profile:open = %d %s, want 403 with no name of an import", name, got.code, got.body)
		}
	}
}

// TestEachWriteHasARefusalCase fails for a new route that writes and has no case in
// refusalCases. A route goes on the list below only when no refusal of it can have a
// name that the caller did not send.
func TestEachWriteHasARefusalCase(t *testing.T) {
	t.Parallel()

	const needsOpen = "it does not write the document, and it needs profile:open"

	noStoredName := map[string]string{
		"POST /profile-attachments":                          needsOpen,
		"POST /profile-attachments/{attachment}/reauthorize": needsOpen,
		"DELETE /profile-attachments/{attachment}":           "it reads no document",
		"DELETE /profiles/{profile}/tags/{tag}":              "it reads no document",
		"PATCH /profiles/{profile}/labels":                   "it reads no document",
		"PATCH /profiles/{profile}/settings":                 "it reads no document",
		"POST /profiles/{profile}/open":                      needsOpen,
	}

	covered := map[string]bool{}
	for _, tc := range refusalCases() {
		covered[tc.route] = true
	}

	for _, rt := range newRefusalFixture(t).handler.Routes() {
		if rt.Method == http.MethodGet {
			continue
		}

		name := rt.Method + " " + strings.TrimPrefix(rt.Path, "/api/dustpan/v1/namespaces/{namespace}")
		if _, listed := noStoredName[name]; listed == covered[name] {
			t.Errorf("%s: a case = %t, on the list = %t, want one of them", name, covered[name], listed)
		}
	}
}
