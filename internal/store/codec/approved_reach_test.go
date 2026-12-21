package codec_test

import (
	"cmp"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

func TestApprovedReach(t *testing.T) {
	t.Parallel()

	role, ok := access.BuiltInRole(access.RoleSiteAdministrator)
	if !ok {
		t.Fatal("missing site administrator role")
	}
	checkReach(t, access.RoleApprovedReach(role, identity.ServerObject()),
		`[["principal:manage-tokens","@server"]]`)
	var empty access.Role
	checkReach(t, access.RoleApprovedReach(empty, identity.ServerObject()), "")
	checkReach(t, []access.HeldAction{}, "")

	obj, err := identity.ParseObject(`pulumi:team/é "a"\b <&> �`)
	if err != nil {
		t.Fatal(err)
	}
	workspace := reachObject(t, "opentofu:team/a-b").WithUnitID("ws-abc")
	checkReach(t, []access.HeldAction{{Action: identity.ActionUnitRead, Object: workspace}},
		`[["unit:read","unit:ws-abc:opentofu:team/a-b"]]`)
	first := identity.NamespaceObject("alpha")
	checkReach(t, []access.HeldAction{
		{Action: identity.ActionUnitRead, Object: first},
		{Action: identity.ActionUnitRead, Object: obj.WithUnitID("stk-web")},
		{Action: identity.ActionUnitReadOutputs, Object: first},
	}, `[["unit:read","alpha"],["unit:read","unit:stk-web:pulumi:team/é \"a\"\\b \u003c\u0026\u003e �"],["unit:read-outputs","alpha"]]`)
}

func checkReach(t *testing.T, reach []access.HeldAction, want string) {
	t.Helper()

	before := slices.Clone(reach)
	text, err := codec.EncodeApprovedReach(reach)
	if err != nil || text != want || !slices.Equal(reach, before) {
		t.Fatalf("encode = %q, %v, want %q and unchanged input", text, err, want)
	}
	got, err := codec.DecodeApprovedReach(text)
	if err != nil || !slices.Equal(got, before) || (want == "" && got != nil) {
		t.Fatalf("decode = %v, %v, want %v", got, err, before)
	}
}

func TestDecodeApprovedReachRejects(t *testing.T) {
	t.Parallel()

	const pair = `["unit:read","alpha"]`
	for name, input := range map[string]string{
		"malformed":            `[["canary"`,
		"trailing value":       `[` + pair + `][]`,
		"empty array":          `[]`,
		"null":                 `null`,
		"null pair":            `[null]`,
		"null action":          `[[null,"alpha"]]`,
		"null object":          `[["unit:read",null]]`,
		"wrong type":           `[["unit:read",1]]`,
		"short":                `[["unit:read"]]`,
		"long":                 `[["unit:read","alpha","canary"]]`,
		"space":                `[ ` + pair + `]`,
		"newline":              "[" + pair + "]\n",
		"escape":               `[["unit:read","\u0061lpha"]]`,
		"surrogate":            `[["unit:read","unit:stk-web:pulumi:team/\ud800"]]`,
		"invalid action bytes": `[["unit:` + "\xff" + `","alpha"]]`,
		"invalid UTF-8":        `[["unit:read","unit:stk-web:pulumi:team/` + "\xff" + `"]]`,
		"invalid object":       `[["unit:read","canary:"]]`,
		"duplicate":            `[` + pair + `,` + pair + `]`,
		"objects":              `[["unit:read","beta"],` + pair + `]`,
		"actions":              `[["unit:read-outputs","alpha"],["unit:read","beta"]]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRefusal(t, input, access.ErrInvalid)
		})
	}
	checkRefusal(t, `[["unit:read","alpha"],["zzz:canary","beta"]]`, access.ErrUnknownAction)
}

// The canonical text check would also refuse a third field. Check
// the pair error separately so that it cannot hide a missing length check.
func TestApprovedReachPairLength(t *testing.T) {
	t.Parallel()
	got, err := codec.DecodeApprovedReach(`[["unit:read","alpha","canary"]]`)
	if got != nil || err == nil || err.Error() != access.ErrInvalid.Error()+": invalid approved reach pair" {
		t.Fatal("expected the pair error and no reach")
	}
}

func checkRefusal(t *testing.T, input string, want error) {
	t.Helper()

	got, err := codec.DecodeApprovedReach(input)
	if got != nil || !errors.Is(err, want) || strings.Contains(err.Error(), "canary") {
		t.Fatalf("decode must return nil and a redacted %v error", want)
	}
}

func TestEncodeApprovedReachRejects(t *testing.T) {
	t.Parallel()

	a := access.HeldAction{Action: identity.ActionUnitRead, Object: identity.NamespaceObject("alpha")}
	b := access.HeldAction{Action: a.Action, Object: identity.NamespaceObject("beta")}
	later := access.HeldAction{Action: identity.ActionUnitReadOutputs, Object: a.Object}
	for name, reach := range map[string][]access.HeldAction{
		"duplicate":      {a, a},
		"objects":        {b, a},
		"actions":        {later, b},
		"invalid object": {{Action: a.Action, Object: identity.NamespaceObject("canary:")}},
		"invalid UTF-8":  {{Action: a.Action, Object: identity.NamespaceObject("canary\xff")}},
		"wrong kind":     {{Action: a.Action, Object: identity.NamespaceObject("@server")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkEncodeRefusal(t, reach, access.ErrInvalid)
		})
	}
	checkEncodeRefusal(t, []access.HeldAction{a, {Action: "zzz:canary", Object: b.Object}}, access.ErrUnknownAction)
}

func checkEncodeRefusal(t *testing.T, reach []access.HeldAction, want error) {
	t.Helper()

	before := slices.Clone(reach)
	got, err := codec.EncodeApprovedReach(reach)
	if got != "" || !errors.Is(err, want) || strings.Contains(err.Error(), "canary") || !slices.Equal(reach, before) {
		t.Fatalf("encode must return empty text and a redacted %v error without changing the input", want)
	}
}

func reachObject(t *testing.T, name string) identity.Object {
	t.Helper()
	obj, err := identity.ParseObject(name)
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestApprovedReachProofCapture(t *testing.T) {
	t.Parallel()
	// A cover proof returns object order. Only the capture copy uses storage order.
	col := identity.CollectionObject("acme", "blue").WithCollectionID("col-blue")
	unit := reachObject(t, "pulumi:acme/web/prod").WithUnitID("stk-web-prod")
	proof := []access.HeldAction{
		{Action: identity.ActionUnitRead, Object: col},
		{Action: identity.ActionUnitReadOutputs, Object: col},
		{Action: identity.ActionUnitRead, Object: unit},
		{Action: identity.ActionUnitReadOutputs, Object: unit},
	}
	checkEncodeRefusal(t, proof, access.ErrInvalid)
	capture := slices.Clone(proof)
	slices.SortFunc(capture, func(a, b access.HeldAction) int {
		return cmp.Or(cmp.Compare(a.Action, b.Action), cmp.Compare(a.Object.String(), b.Object.String()))
	})
	checkReach(
		t,
		capture,
		`[["unit:read","collection:col-blue:acme/blue"],["unit:read","unit:stk-web-prod:pulumi:acme/web/prod"],`+
			`["unit:read-outputs","collection:col-blue:acme/blue"],["unit:read-outputs","unit:stk-web-prod:pulumi:acme/web/prod"]]`,
	)
}

func TestApprovedReachIdentity(t *testing.T) {
	t.Parallel()
	for name, targets := range map[string][]string{
		"unit":       {"unit:stk-x:pulumi:team/a", "unit:stk-y:pulumi:team/b", "unit:stk-x:pulumi:team/c"},
		"collection": {"collection:col-x:team/a", "collection:col-y:team/b", "collection:col-x:team/c"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reach := make([]access.HeldAction, 0, len(targets))
			pairs := make([]string, 0, len(targets))
			for _, target := range targets {
				pair := `["unit:read","` + target + `"]`
				text := "[" + pair + "]"
				decoded, err := codec.DecodeApprovedReach(text)
				if err != nil || len(decoded) != 1 {
					t.Fatalf("decode = %v, %v", decoded, err)
				}
				checkReach(t, decoded, text)
				reach = append(reach, decoded[0])
				pairs = append(pairs, pair)
			}
			checkEncodeRefusal(t, reach, access.ErrInvalid)
			checkRefusal(t, "["+strings.Join(pairs, ",")+"]", access.ErrInvalid)
			// A replacement can use the old label with a different ID.
			replacement := reach[0].Object.WithUnitID("stk-y").WithCollectionID("col-y")
			checkReach(t, []access.HeldAction{{Action: identity.ActionUnitRead, Object: replacement}},
				"["+strings.Replace(pairs[0], "-x:", "-y:", 1)+"]")
		})
	}
}

func TestApprovedReachInvalidTarget(t *testing.T) {
	t.Parallel()
	unit := reachObject(t, "pulumi:team/a")
	col := identity.CollectionObject("team", "blue")
	for _, obj := range []identity.Object{
		unit, col, unit.WithUnitID("stk-"), col.WithCollectionID("col-"),
		unit.WithUnitID("stk-canary:x"), col.WithCollectionID("col-canary/x"),
	} {
		checkEncodeRefusal(t, []access.HeldAction{{Action: identity.ActionUnitRead, Object: obj}}, access.ErrInvalid)
	}
	for _, target := range []string{
		"pulumi:team/a", "team/blue", "unit::pulumi:team/a", "collection::team/blue",
		"unit:stk-:pulumi:team/a", "collection:col-:team/blue", "unit:col-x:pulumi:team/a", "collection:stk-x:team/blue",
		"unit:stk-x:team/blue", "collection:col-x:pulumi:team/a", "unit:stk-canary/:pulumi:team/a", "collection:col-canary/:team/blue",
		"unit:stk-x", "unit:stk-x:canary:", "collection:col-x:", "unit:stk-" + strings.Repeat("x", 61) + ":pulumi:team/a",
	} {
		checkRefusal(t, `[["unit:read","`+target+`"]]`, access.ErrInvalid)
	}
}
