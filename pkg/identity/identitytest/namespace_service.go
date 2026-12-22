package identitytest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// nsCase is one check of a principal with the subject of a namespace service
// principal.
type nsCase struct {
	name   string
	edit   func(p *identity.Principal)
	action identity.Action
	obj    identity.Object
}

// RunNamespaceService executes the reserved subject suite against Authorizers
// produced by newAuthorizer. The factory gives an Authorizer with no grant. A
// principal with the reserved subject of acme is denied every action on every
// object with ErrDenied: also in the form that the removed namespace service
// principal had, with the server credential, and also with the admin flag.
func RunNamespaceService(t *testing.T, newAuthorizer AuthorizerFactory) {
	t.Helper()

	cases := nsCases(t, mustUnit(t, "acme", "web/prod"))

	for i := range cases {
		tc := &cases[i]

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := ReservedPrincipal("acme")

			if tc.edit != nil {
				tc.edit(&p)
			}

			err := newAuthorizer(t).Authorize(t.Context(), p, tc.action, tc.obj)

			if !errors.Is(err, identity.ErrDenied) {
				t.Errorf("Authorize(%s, %s, %s) = %v, want ErrDenied", p.Subject, tc.action, tc.obj, err)
			}
		})
	}
}

// ReservedPrincipal returns a principal with the reserved subject of ns, in the
// form that the removed namespace service principal had: a service with the
// server credential.
func ReservedPrincipal(ns namespace.Name) identity.Principal {
	var p identity.Principal
	p.Subject = identity.NamespaceServiceSubject(ns)
	p.DisplayName = "Reserved subject of " + ns.String()
	p.Kind = identity.KindService
	p.Credential = identity.CredentialServer

	return p
}

// nsCases returns the cases of RunNamespaceService. own is a unit of acme.
func nsCases(t *testing.T, own identity.Object) []nsCase {
	t.Helper()

	other := mustUnit(t, "beta", "web/prod")
	admin := func(p *identity.Principal) { p.Admin = true }
	actions := testActions()
	forged := forgedEdits()

	cases := make([]nsCase, 0, 8+2*len(actions)+len(forged))
	cases = append(
		cases,
		nsCase{
			name: "the action that the removed principal held", edit: nil, action: identity.ActionUnitRunPlan,
			obj: own,
		},
		nsCase{
			name: "a unit of another namespace", edit: nil, action: identity.ActionUnitRunPlan,
			obj: other,
		},
		nsCase{
			name: "the namespace object", edit: nil, action: identity.ActionUnitRunPlan,
			obj: identity.NamespaceObject("acme"),
		},
		nsCase{
			name: "the server object", edit: nil, action: identity.ActionUnitRunPlan,
			obj: identity.ServerObject(),
		},
		nsCase{name: "the apply action", edit: nil, action: identity.ActionUnitRunApply, obj: own},
		nsCase{name: "an unknown action", edit: nil, action: identity.Action("server:future"), obj: own},
		nsCase{
			name: "the admin flag on the server", edit: admin, action: identity.ActionServerBackup,
			obj: identity.ServerObject(),
		},
		nsCase{
			name: "the admin flag on another namespace", edit: admin, action: identity.ActionUnitRunPlan,
			obj: other,
		},
	)

	for _, action := range actions {
		cases = append(cases,
			nsCase{name: "action " + string(action), edit: nil, action: action, obj: own},
			nsCase{
				name: "action " + string(action) + " with the admin flag", edit: admin, action: action,
				obj: own,
			},
		)
	}

	for name, edit := range forged {
		cases = append(
			cases,
			nsCase{name: name, edit: edit, action: identity.ActionUnitRunPlan, obj: own},
		)
	}

	return cases
}

// forgedEdits returns the changes of a principal with a reserved subject.
func forgedEdits() map[string]func(p *identity.Principal) {
	return map[string]func(p *identity.Principal){
		"an access token credential": func(p *identity.Principal) { p.Credential = identity.CredentialAccessToken },
		"an empty credential":        func(p *identity.Principal) { p.Credential = "" },
		"a person kind":              func(p *identity.Principal) { p.Kind = identity.KindPerson },
		"an uppercase prefix":        func(p *identity.Principal) { p.Subject = "SYSTEM:NAMESPACE-SERVICE:acme" },
		"trailing text":              func(p *identity.Principal) { p.Subject = identity.NamespaceServicePrefix + "acme " },
		"an empty namespace":         func(p *identity.Principal) { p.Subject = identity.NamespaceServicePrefix },
		"a namespace path": func(p *identity.Principal) {
			p.Subject = identity.NamespaceServicePrefix + "acme/beta"
		},
		"an access token and the admin flag": func(p *identity.Principal) {
			p.Credential, p.Admin = identity.CredentialAccessToken, true
		},
	}
}

// mustUnit returns the object of the Pulumi unit name in the namespace ns.
func mustUnit(t *testing.T, ns, name string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("pulumi", namespace.Name(ns), name)
	if err != nil {
		t.Fatalf("unit %s/%s: %v", ns, name, err)
	}

	return obj
}
