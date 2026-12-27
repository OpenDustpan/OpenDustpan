package dustpan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	delayedReaderID = "prn-reader"
	delayedTarget   = "stk-target-canary"
	delayedSource   = "ws-source-canary"
	sourceKey       = "sourceUnitId"
	delayedType     = "trigger.delivery-delayed"
)

var errDelayedCanary = errors.New("private dependency canary")

type delayedProbe struct {
	inventory.Reader
	identity.Authorizer
	stubPrincipals
	stubNamespaces

	n                              notify.Notification
	id                             string
	target, source                 inventory.Entry
	targetErr, sourceErr, auditErr error
	grants                         map[string]error
	calls                          []string
	denied                         []denial
	actor                          identity.Principal
}

func newDelayedProbe() *delayedProbe {
	var f delayedProbe
	f.id = delayedReaderID
	f.p = testPrincipal()
	f.p.ID, f.p.Subject, f.p.Kind, f.p.Source = f.id, "ada", principal.KindPerson, principal.SourceLocal
	f.ns = liveShop()
	f.ns.Name = "acme"
	f.target = inventoryEntry("current/target-canary", delayedTarget)
	f.target.Tool = "pulumi"
	f.source = inventoryEntry("source-name-canary", delayedSource)
	f.n = readerNotification(notify.NewNamespaceScope(f.ns.ID, f.ns.Name), "pulumi:acme/old/target-canary")
	f.n.Type, f.n.ObjectID = delayedType, delayedTarget
	f.n.Attributes = map[string]string{sourceKey: delayedSource, "extra": "metadata-canary"}
	f.grants = map[string]error{}
	f.Reader = &f
	return &f
}

func (f *delayedProbe) GetUnit(_ context.Context, id string) (inventory.Entry, error) {
	f.calls = append(f.calls, "get "+id)
	if id == delayedTarget {
		return f.target, f.targetErr
	}
	return f.source, f.sourceErr
}

func (f *delayedProbe) Authorize(_ context.Context, p identity.Principal, a identity.Action, o identity.Object) error {
	if p != principalIdentity(f.p) {
		return errDelayedCanary
	}
	f.calls = append(f.calls, string(a)+" "+o.String()+" "+o.UnitID())
	return f.grants[o.UnitID()]
}

func (f *delayedProbe) Deny(
	_ context.Context, p identity.Principal, a identity.Action, o identity.Object, reason string,
) error {
	f.actor = p
	f.denied = append(f.denied, denial{action: a, object: o, reason: reason})
	return f.auditErr
}

func (f *delayedProbe) service(ns namespace.Name) {
	f.p.Kind, f.p.Namespace = principal.KindService, ns
	f.p.Subject = principal.NamespaceSubjectPrefix + f.id
	f.p = f.p.WithStoredName("reader")
}

func (f *delayedProbe) reader() *notifyReader {
	return &notifyReader{
		units:      f.Reader,
		principals: f.stubPrincipals,
		namespaces: f.stubNamespaces,
		authz:      f,
		denials:    f,
	}
}

func TestDelayedReader(t *testing.T) {
	t.Parallel()
	calls := []string{
		notify.ActionRead + " acme ",
		"get " + delayedTarget,
		"unit:read pulumi:acme/current/target-canary " + delayedTarget,
		"get " + delayedSource,
		"unit:read opentofu:acme/source-name-canary " + delayedSource,
	}
	cases := []struct {
		name          string
		change        func(*delayedProbe)
		count         int
		reason, actor string
		failed        bool
	}{
		{"renamed target", func(*delayedProbe) {}, 5, "", "", false},
		{
			"invalid reader", func(f *delayedProbe) { f.id = "bad\ncanary" },
			0, reasonUnknownPrincipal, "principal:invalid", false,
		},
		{
			"missing reader", func(f *delayedProbe) { f.stubPrincipals.err = principal.ErrNotFound },
			0, reasonUnknownPrincipal, delayedReaderID, false,
		},
		{
			"reader error", func(f *delayedProbe) { f.stubPrincipals.err = errDelayedCanary },
			0, reasonDelayedPrincipal, delayedReaderID, true,
		},
		{
			"other reader", func(f *delayedProbe) { f.p.ID = "prn-other" },
			0, reasonUnknownPrincipal, delayedReaderID, false,
		},
		{
			"corrupt reader", func(f *delayedProbe) { f.p.Subject = "" },
			0, reasonUnknownPrincipal, delayedReaderID, false,
		},
		{
			"foreign service", func(f *delayedProbe) { f.service("other") },
			0, reasonNoGrant, principal.NamespaceSubjectPrefix + delayedReaderID, false,
		},
		{
			"local service", func(f *delayedProbe) { f.service("acme") },
			5, "", "", false,
		},
		{
			"disabled", func(f *delayedProbe) { f.p.DisabledAt = time.Unix(1, 0) },
			0, reasonDisabledPrincipal, "ada", false,
		},
		{
			"server", func(f *delayedProbe) { f.n.Scope = notify.ServerScope() },
			0, reasonNamespaceGone, "ada", false,
		},
		{
			"no name", func(f *delayedProbe) { f.n.Scope = notify.StoredScope("ns-shop-2", "") },
			0, reasonNamespaceGone, "ada", false,
		},
		{
			"invalid scope", func(f *delayedProbe) { f.n.Scope = notify.StoredScope("bad", "acme") },
			0, reasonNamespaceGone, "ada", false,
		},
		{
			"missing namespace", func(f *delayedProbe) { f.stubNamespaces.err = namespace.ErrNotFound },
			0, reasonNamespaceGone, "ada", false,
		},
		{
			"namespace error", func(f *delayedProbe) { f.stubNamespaces.err = errDelayedCanary },
			0, reasonNamespacePort, "ada", true,
		},
		{
			"replacement", func(f *delayedProbe) { f.ns.ID = "ns-other" },
			0, reasonScopeIDMismatch, "ada", false,
		},
		{
			"namespace mismatch", func(f *delayedProbe) { f.ns.Name = "other" },
			0, reasonScopeIDMismatch, "ada", false,
		},
		{
			"scope denied", func(f *delayedProbe) { f.grants[""] = identity.ErrDenied },
			1, reasonNoGrant, "ada", false,
		},
		{
			"scope error", func(f *delayedProbe) { f.grants[""] = errDelayedCanary },
			1, reasonAuthorizer, "ada", true,
		},
		{
			"no inventory", func(f *delayedProbe) { f.Reader = nil },
			1, reasonDelayedInventory, "ada", true,
		},
		{
			"not unit", func(f *delayedProbe) { f.n.Object = "acme" },
			1, reasonDelayedUnit, "ada", false,
		},
		{
			"foreign object", func(f *delayedProbe) { f.n.Object = "pulumi:other/app/prod" },
			1, reasonDelayedUnit, "ada", false,
		},
		{
			"missing target ID", func(f *delayedProbe) { f.n.ObjectID = "" },
			1, reasonDelayedUnit, "ada", false,
		},
		{
			"bad target ID", func(f *delayedProbe) { f.n.ObjectID = "bad/id" },
			1, reasonDelayedUnit, "ada", false,
		},
		{
			"missing target", func(f *delayedProbe) { f.targetErr = inventory.ErrUnitNotFound },
			2, reasonDelayedUnit, "ada", false,
		},
		{
			"target error", func(f *delayedProbe) { f.targetErr = errDelayedCanary },
			2, reasonDelayedInventory, "ada", true,
		},
		{
			"foreign target", func(f *delayedProbe) { f.target.Namespace = "other" },
			2, reasonDelayedUnit, "ada", false,
		},
		{
			"target ID", func(f *delayedProbe) { f.target.UnitID = "stk-other" },
			2, reasonDelayedUnit, "ada", false,
		},
		{
			"target tool", func(f *delayedProbe) { f.target.Tool = "opentofu" },
			2, reasonDelayedUnit, "ada", false,
		},
		{
			"target name", func(f *delayedProbe) { f.target.Name = "" },
			2, reasonDelayedUnit, "ada", false,
		},
		{
			"target denied", func(f *delayedProbe) { f.grants[delayedTarget] = identity.ErrDenied },
			3, reasonNoGrant, "ada", false,
		},
		{
			"target undecided", func(f *delayedProbe) { f.grants[delayedTarget] = errDelayedCanary },
			3, reasonAuthorizer, "ada", true,
		},
		{
			"no attributes", func(f *delayedProbe) { f.n.Attributes = nil },
			3, reasonDelayedUnit, "ada", false,
		},
		{
			"malformed source", func(f *delayedProbe) { f.n.Attributes[sourceKey] = "bad/id" },
			3, reasonDelayedUnit, "ada", false,
		},
		{
			"long source", func(f *delayedProbe) { f.n.Attributes[sourceKey] = strings.Repeat("x", 101) },
			3, reasonDelayedUnit, "ada", false,
		},
		{
			"self", func(f *delayedProbe) { f.n.Attributes[sourceKey] = delayedTarget },
			3, reasonDelayedUnit, "ada", false,
		},
		{
			"missing source", func(f *delayedProbe) { f.sourceErr = inventory.ErrUnitNotFound },
			4, reasonDelayedUnit, "ada", false,
		},
		{
			"source error", func(f *delayedProbe) { f.sourceErr = errDelayedCanary },
			4, reasonDelayedInventory, "ada", true,
		},
		{
			"foreign source", func(f *delayedProbe) { f.source.Namespace = "other" },
			4, reasonDelayedUnit, "ada", false,
		},
		{
			"source ID", func(f *delayedProbe) { f.source.UnitID = "ws-other" },
			4, reasonDelayedUnit, "ada", false,
		},
		{
			"source name", func(f *delayedProbe) { f.source.Name = "bad:name" },
			4, reasonDelayedUnit, "ada", false,
		},
		{
			"source tool", func(f *delayedProbe) { f.source.Tool = "" },
			4, reasonDelayedUnit, "ada", false,
		},
		{
			"source denied", func(f *delayedProbe) { f.grants[delayedSource] = identity.ErrDenied },
			5, reasonNoGrant, "ada", false,
		},
		{
			"source IP", func(f *delayedProbe) { f.grants[delayedSource] = ipallow.ErrAddressNotAllowed },
			5, reasonAddress, "ada", false,
		},
		{
			"source undecided", func(f *delayedProbe) { f.grants[delayedSource] = errDelayedCanary },
			5, reasonAuthorizer, "ada", true,
		},
		{
			"audit error",
			func(f *delayedProbe) { f.grants[delayedSource] = identity.ErrDenied; f.auditErr = errDelayedCanary },
			5,
			reasonNoGrant,
			"ada",
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newDelayedProbe()
			tc.change(f)
			ok, err := f.reader().CanRead(t.Context(), f.id, f.n)
			var wantErr error
			if tc.failed {
				wantErr = errDelayedRead
			}
			if ok != (tc.reason == "") || !errors.Is(err, wantErr) ||
				fmt.Sprint(err) != fmt.Sprint(wantErr) || !slices.Equal(f.calls, calls[:tc.count]) {
				t.Fatalf("read = %v, %v, calls %v", ok, err, f.calls)
			}
			f.checkDenial(t, tc.reason, tc.actor)
		})
	}
}

func (f *delayedProbe) checkDenial(t *testing.T, reason, actor string) {
	t.Helper()
	var want []denial
	if reason != "" {
		d := denial{action: identity.ActionUnitRead, object: identity.NamespaceObject("acme"), reason: reason}
		if len(f.calls) == 0 {
			d.object = identity.ServerObject()
		}
		if len(f.calls) == 0 || len(f.calls) == 1 && (reason == reasonNoGrant || reason == reasonAuthorizer) {
			d.action = notify.ActionRead
		}
		want = append(want, d)
	}
	if !slices.Equal(f.denied, want) || f.actor.Subject != actor {
		t.Fatalf("denials = %+v by %q, want %+v by %q", f.denied, f.actor.Subject, want, actor)
	}
}

func TestDelayedReaderBeforeAttempt(t *testing.T) {
	t.Parallel()
	f := newDelayedProbe()
	ports := struct {
		notify.Reader
		notify.FilterObjects
		notify.Contacts
	}{f.reader(), nil, nil}
	var sub notify.Subscription
	sub.CreatedBy, sub.Scope, sub.State = f.id, f.n.Scope, notify.SubscriptionStateActive
	sub.ID, sub.Sink = "sub-reader", "snk-reader"
	if err := sub.Validate(); err != nil {
		t.Fatal(err)
	}
	routed, err := notify.Route(t.Context(), f.n, []notify.Subscription{sub}, ports, nil)
	if err != nil || len(routed) != 1 {
		t.Fatalf("route = %v, %v", routed, err)
	}
	var d notify.Delivery
	d.ID, d.Notification, d.Principal = "dlv-reader", f.n.ID, f.id
	d.Subscription, d.Sink, d.Scope = sub.ID, sub.Sink, sub.Scope
	d.CreatedAt, d.NextAt, d.State = f.n.At, f.n.At, notify.DeliveryPending
	if err = d.Validate(); err != nil {
		t.Fatal(err)
	}
	if err = notify.BeforeAttempt(t.Context(), d, sub, f.n, ports); err != nil {
		t.Fatal(err)
	}
	f.grants[delayedSource] = identity.ErrDenied
	d.Attempts++
	err = notify.BeforeAttempt(t.Context(), d, sub, f.n, ports)
	if !errors.Is(err, notify.ErrNoAccess) || strings.Contains(fmt.Sprint(err), "canary") {
		t.Fatalf("attempt = %v", err)
	}
	f.checkDenial(t, reasonNoGrant, "ada")
	f.denied = nil
	routed, err = notify.Route(t.Context(), f.n, []notify.Subscription{sub}, ports, nil)
	if err != nil || len(routed) != 0 {
		t.Fatalf("route after refusal = %v, %v", routed, err)
	}
	f.checkDenial(t, reasonNoGrant, "ada")
}
