package session_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// reachCheck is the check of a caller that ProviderAdmin gives to the store.
type reachCheck = func(ctx context.Context, r principal.GroupReads, principals, groups []string) error

// allowReach is the check of a caller that has the reach of every person.
func allowReach(context.Context, principal.GroupReads, []string, []string) error { return nil }

// errNoReach is the refusal of refuseReach.
var errNoReach = errors.New("the check refuses the caller")

// refuseReach is the check of a caller that lacks the reach of a person.
func refuseReach(context.Context, principal.GroupReads, []string, []string) error { return errNoReach }

// reached runs reach as a store does. It refuses a nil check.
func (m *memProviderConfigs) reached(ctx context.Context, reach reachCheck) error {
	if reach == nil {
		return fmt.Errorf("%w: no check", identity.ErrDenied)
	}

	return reach(ctx, nil, nil, nil)
}

// TestProviderAdminPassesTheReachCheck proves for each kind of provider that a
// create, a change of the client and an enable give the check of the caller to
// the store and return its refusal, that a missing check refuses, and that a
// refusal changes nothing.
func TestProviderAdminPassesTheReachCheck(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]session.ProviderInput{"OpenID": corpInput(), "OAuth": hubInput()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkReachPassed(t, in)
		})
	}
}

// checkReachPassed runs the cases of TestProviderAdminPassesTheReachCheck for the
// provider in.
func checkReachPassed(t *testing.T, in session.ProviderInput) {
	t.Helper()

	f := newAdminFixture(t)
	client, on, off := "other", true, false

	create := func(check reachCheck) error {
		_, err := f.admin.Create(t.Context(), sessionCallerEntry(), in, check)

		return err
	}
	change := func(version int64, clientID *string, enabled *bool) func(check reachCheck) error {
		return func(check reachCheck) error {
			_, _, err := f.admin.Update(
				t.Context(),
				sessionCallerEntry(),
				in.ID,
				oauthChange(
					version,
					func(c *session.ProviderChange) { c.ClientID, c.Enabled = clientID, enabled },
				),
				check,
			)

			return err
		}
	}

	wantReachRefusals(t, "create", create)

	if list, err := f.admin.List(t.Context()); err != nil || len(list) != 0 {
		t.Fatalf("list after the refusals = %+v, %v; want none", list, err)
	}

	if err := create(allowReach); err != nil {
		t.Fatalf("create: %v", err)
	}

	wantReachRefusals(t, "change of the client", change(1, &client, nil))

	// A disable narrows who can sign in, so it needs no check.
	if err := change(1, nil, &off)(nil); err != nil {
		t.Fatalf("disable: %v", err)
	}

	wantReachRefusals(t, "enable", change(2, nil, &on))
}

// wantReachRefusals checks that write returns the refusal of its check, and that
// it refuses with no check.
func wantReachRefusals(t *testing.T, what string, write func(check reachCheck) error) {
	t.Helper()

	if err := write(refuseReach); !errors.Is(err, errNoReach) {
		t.Fatalf("%s: err = %v, want the refusal of the check", what, err)
	}

	if err := write(nil); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("%s with no check: err = %v, want ErrDenied", what, err)
	}
}

// guardedFields are the fields whose change needs the reach of the people.
// Enabled and AutoCreate need it for a change to true only.
func guardedFields() []string {
	return []string{
		"AutoCreate", "CASServerURL", "CASSubjectAttribute", "ClientID", "Directory", "Enabled", "HeaderAudience",
		"HeaderClientID", "HeaderIssuer", "HeaderKeyURL", "HeaderName", "HeaderPreset", "HeaderSignerARN",
		"HeaderTrustedProxies", "ID", "Issuer", "Mode", "OAuth.AuthorizationURL", "OAuth.TokenURL",
		"OAuth.UserinfoURL", "Scopes", "SealedSecret", "Unreadable",
	}
}

// harmlessFields are the fields whose change cannot let another person in.
func harmlessFields() []string {
	return []string{
		"CreatedAt",
		"DisplayName",
		"OAuth.EmailClaim",
		"OAuth.NameClaim",
		"OAuth.UsernameClaim",
		"UpdatedAt",
		"Version",
	}
}

// changedFields returns one provider for each field of p, by the name of the
// field, in which only that field has another value.
func changedFields(t *testing.T, p session.ProviderConfig) map[string]session.ProviderConfig {
	t.Helper()

	out := map[string]session.ProviderConfig{}

	for i := range reflect.TypeFor[session.ProviderConfig]().NumField() {
		f := reflect.TypeFor[session.ProviderConfig]().Field(i)
		if f.Name != "OAuth" {
			q := p
			changeValue(t, f.Name, reflect.ValueOf(&q).Elem().Field(i))
			out[f.Name] = q

			continue
		}

		for j := range f.Type.NumField() {
			q := p
			changeValue(t, f.Name, reflect.ValueOf(&q).Elem().Field(i).Field(j))
			out["OAuth."+f.Type.Field(j).Name] = q
		}
	}

	return out
}

// changeValue gives v another value.
func changeValue(t *testing.T, name string, v reflect.Value) {
	t.Helper()

	switch old := v.Interface().(type) {
	case time.Time:
		v.Set(reflect.ValueOf(old.Add(time.Hour)))
	case string, session.ProviderMode:
		v.SetString("another value")
	case []string:
		v.Set(reflect.ValueOf([]string{"another scope"}))
	case []netip.Prefix:
		v.Set(reflect.ValueOf([]netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}))
	case []byte:
		v.SetBytes([]byte("another secret"))
	case json.RawMessage:
		v.Set(reflect.ValueOf(json.RawMessage(`{"url":"ldaps://other.example.org"}`)))
	case int64:
		v.SetInt(old + 1)
	case bool:
		v.SetBool(!old)
	default:
		t.Fatalf("the field %s has a type that this test cannot change", name)
	}
}

// TestNeedsReachGuardsEachField proves that each field of a provider is in
// exactly one group, guarded or harmless, and that NeedsReach agrees. A new
// field fails the test until it has a group.
func TestNeedsReachGuardsEachField(t *testing.T) {
	t.Parallel()

	var p session.ProviderConfig

	fields := changedFields(t, p)

	for name, changed := range fields {
		guarded, harmless := slices.Contains(guardedFields(), name), slices.Contains(harmlessFields(), name)
		if guarded == harmless {
			t.Errorf("%s: guarded %t, harmless %t; want one of them", name, guarded, harmless)
		}

		if got := changed.NeedsReach(p); got != guarded {
			t.Errorf("a change of %s needs the reach: %t, want %t", name, got, guarded)
		}
	}

	if want := len(guardedFields()) + len(harmlessFields()); len(fields) != want {
		t.Errorf("fields = %d, want %d: a list names a field that does not exist", len(fields), want)
	}

	if p.NeedsReach(p) {
		t.Error("no change needs the reach, want that it does not")
	}
}

// TestNeedsReachOfANarrowerProvider proves that a disable and an end of the
// automatic create need no check, and that a change of a disabled provider does.
func TestNeedsReachOfANarrowerProvider(t *testing.T) {
	t.Parallel()

	var narrow session.ProviderConfig

	wide := narrow
	wide.Enabled, wide.AutoCreate = true, true

	if narrow.NeedsReach(wide) {
		t.Error("a disable needs the reach, want that it does not")
	}

	moved := narrow
	moved.ClientID = "other"

	if !moved.NeedsReach(narrow) {
		t.Error("a new client of a disabled provider needs no reach, want that it does")
	}

	empty := narrow
	empty.Scopes, empty.HeaderTrustedProxies, empty.SealedSecret = []string{}, []netip.Prefix{}, []byte{}

	if empty.NeedsReach(narrow) {
		t.Error("an empty list instead of nil needs the reach, want that it does not")
	}
}
