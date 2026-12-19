package identity_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// profileForm is what the accessors of a parsed profile or folder answer.
type profileForm struct {
	raw, id, folder string
	ns              namespace.Name
}

// checkProfileForm fails unless obj answers want through each accessor.
func checkProfileForm(t *testing.T, obj identity.Object, want profileForm) {
	t.Helper()

	got := profileForm{raw: obj.String(), id: obj.ProfileID(), folder: obj.ProfileFolder(), ns: obj.Namespace()}
	if got != want {
		t.Errorf("object = %+v, want %+v", got, want)
	}

	kinds := []bool{obj.IsProfile(), obj.IsProfileFolder(), obj.IsNamespace(), obj.IsCollection(), obj.IsUnit()}
	wantKinds := []bool{want.id != "", want.folder != "", false, false, false}

	if !slices.Equal(kinds, wantKinds) {
		t.Errorf("kinds of %q = %v, want %v", want.raw, kinds, wantKinds)
	}
}

// TestParseProfileObjectRoundTrip proves that the profile and the profile
// folder forms round-trip through ParseObject and the constructors, and that
// each accessor names the part of the form.
func TestParseProfileObjectRoundTrip(t *testing.T) {
	t.Parallel()

	prof := profileForm{raw: "profile/acme/prf-abc123", id: "prf-abc123", folder: "", ns: "acme"}
	folder := profileForm{raw: "profile-folder/acme/payments", id: "", folder: "payments", ns: "acme"}

	for _, want := range []profileForm{prof, folder} {
		obj, err := identity.ParseObject(want.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", want.raw, err)
		}

		checkProfileForm(t, obj, want)
	}

	made, err := identity.ProfileObject("acme", "prf-abc123")
	if err != nil {
		t.Fatalf("ProfileObject: %v", err)
	}

	checkProfileForm(t, made, prof)

	madeFolder, err := identity.ProfileFolderObject("acme", "payments")
	if err != nil {
		t.Fatalf("ProfileFolderObject: %v", err)
	}

	checkProfileForm(t, madeFolder, folder)
}

// TestParseProfilePrefixKeepsCollections proves that the forms with one '/'
// still parse as a collection of the namespace "profile" or
// "profile-folder": the new forms do not take them.
func TestParseProfilePrefixKeepsCollections(t *testing.T) {
	t.Parallel()

	cases := []struct {
		raw, ns, collection string
	}{
		{raw: "acme/payments", ns: "acme", collection: "payments"},
		{raw: "profile/payments", ns: "profile", collection: "payments"},
		{raw: "profile-folder/payments", ns: "profile-folder", collection: "payments"},
		{raw: "profile/prf-abc", ns: "profile", collection: "prf-abc"},
	}

	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()

			obj, err := identity.ParseObject(tc.raw)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.raw, err)
			}

			if !obj.IsCollection() || obj.IsProfile() || obj.IsProfileFolder() ||
				obj.Namespace() != namespace.Name(tc.ns) || obj.CollectionName() != tc.collection {
				t.Fatalf("parse %q = %+v, want the collection %q of %q", tc.raw, obj, tc.collection, tc.ns)
			}
		})
	}
}

// TestParseProfileObjectHostile sends hostile profile and folder forms to
// ParseObject. Each one fails with ErrInvalidObject.
func TestParseProfileObjectHostile(t *testing.T) {
	t.Parallel()

	hostile := map[string]string{
		"name in place of ID":        "profile/acme/aws-prod",
		"bare prefix ID":             "profile/acme/prf-",
		"uppercase ID":               "profile/acme/prf-ABC",
		"underscore in ID":           "profile/acme/prf-a_b",
		"dot in ID":                  "profile/acme/prf-a.b",
		"empty ID":                   "profile/acme/",
		"empty namespace":            "profile//prf-abc",
		"extra segment":              "profile/acme/prf-abc/x",
		"two-segment name":           "profile/acme/payments/aws-prod",
		"trailing slash":             "profile/acme/prf-abc/",
		"hidden rune in ID":          "profile/acme/prf-ab\u202ec",
		"zero width in ID":           "profile/acme/prf-ab\u200bc",
		"newline in ID":              "profile/acme/prf-abc\n",
		"hidden rune in namespace":   "profile/ac\u202eme/prf-abc",
		"space in namespace":         "profile/ac me/prf-abc",
		"colon in namespace":         "profile/a:cme/prf-abc",
		"long ID":                    "profile/acme/prf-" + strings.Repeat("a", 64),
		"folder empty":               "profile-folder/acme/",
		"folder empty namespace":     "profile-folder//payments",
		"folder with prf- prefix":    "profile-folder/acme/prf-abc",
		"folder extra segment":       "profile-folder/acme/payments/aws",
		"folder uppercase":           "profile-folder/acme/Payments",
		"folder space":               "profile-folder/acme/pay ments",
		"folder hidden rune":         "profile-folder/acme/pay\u202ements",
		"folder too long":            "profile-folder/acme/" + strings.Repeat("a", 99),
		"folder colon":               "profile-folder/acme/a:b",
		"profile prefix uppercase":   "Profile/acme/prf-abc",
		"profile prefix dot segment": "profile/../prf-abc",
	}

	for name, raw := range hostile {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			obj, err := identity.ParseObject(raw)
			if !errors.Is(err, identity.ErrInvalidObject) {
				t.Fatalf("parse %q = %+v, %v, want ErrInvalidObject", raw, obj, err)
			}
		})
	}
}

// TestProfileObjectConstructorsHostile sends hostile parts straight to the
// constructors, as if ParseObject did not run. Each one fails with
// ErrInvalidObject.
func TestProfileObjectConstructorsHostile(t *testing.T) {
	t.Parallel()

	profiles := []struct {
		ns namespace.Name
		id string
	}{
		{ns: "acme", id: "aws-prod"},
		{ns: "acme", id: "prf-"},
		{ns: "acme", id: "prf-a/b"},
		{ns: "acme", id: "prf-a\u202eb"},
		{ns: "", id: "prf-abc"},
		{ns: "a/b", id: "prf-abc"},
		{ns: "ac\u202eme", id: "prf-abc"},
	}

	for _, tc := range profiles {
		if obj, err := identity.ProfileObject(tc.ns, tc.id); !errors.Is(err, identity.ErrInvalidObject) {
			t.Errorf("ProfileObject(%q, %q) = %q, %v, want ErrInvalidObject", tc.ns, tc.id, obj.String(), err)
		}
	}

	folders := []struct {
		ns     namespace.Name
		folder string
	}{
		{ns: "acme", folder: ""},
		{ns: "acme", folder: "prf-abc"},
		{ns: "acme", folder: "a/b"},
		{ns: "acme", folder: "Pay"},
		{ns: "acme", folder: "pay\u202e"},
		{ns: "", folder: "payments"},
		{ns: "a/b", folder: "payments"},
	}

	for _, tc := range folders {
		if obj, err := identity.ProfileFolderObject(tc.ns, tc.folder); !errors.Is(err, identity.ErrInvalidObject) {
			t.Errorf("ProfileFolderObject(%q, %q) = %q, %v, want ErrInvalidObject", tc.ns, tc.folder, obj.String(), err)
		}
	}
}

// TestScopeContainsProfileThroughNamespace proves that a scope holds a
// profile or a profile folder only through its namespace.
func TestScopeContainsProfileThroughNamespace(t *testing.T) {
	t.Parallel()

	prof, err := identity.ProfileObject("acme", "prf-abc")
	if err != nil {
		t.Fatal(err)
	}

	folder, err := identity.ProfileFolderObject("acme", "payments")
	if err != nil {
		t.Fatal(err)
	}

	in := identity.Scope{
		Namespaces: []identity.Object{identity.NamespaceObject("acme")}, Collections: nil, Units: nil, Principals: nil,
	}
	other := identity.Scope{
		Namespaces: []identity.Object{identity.NamespaceObject("other")}, Collections: nil, Units: nil, Principals: nil,
	}

	for _, obj := range []identity.Object{prof, folder} {
		if !in.Contains(obj) {
			t.Errorf("scope of acme does not hold %q", obj.String())
		}

		if other.Contains(obj) {
			t.Errorf("scope of other holds %q", obj.String())
		}
	}
}
