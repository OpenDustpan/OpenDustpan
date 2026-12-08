package postgres

// Hostile cases for each guard of namespaceDefaultEntries, sent straight to
// the function, as if the service and the insert were absent.

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const entriesCollectionID = "col-0123456789abcdef"

func entriesFixture(t *testing.T) (namespace.Namespace, *access.NamespaceDefault, audit.Entry) {
	t.Helper()

	nsName, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("parse namespace: %v", err)
	}

	name, err := collection.ParseName("default")
	if err != nil {
		t.Fatalf("parse collection name: %v", err)
	}

	star, err := collection.ParsePattern("*")
	if err != nil {
		t.Fatalf("parse pattern: %v", err)
	}

	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	var e audit.Entry

	e.At, e.Namespace, e.Subject = at, audit.ServerScope, "admin"
	e.Action, e.Object = "server:manage-access", "namespace:acme"
	e.SourceIP, e.UserAgent = "192.0.2.1", "test"
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess
	e.Reason = "default placement of a new namespace"

	d := new(access.NamespaceDefault)
	d.Collection.CreatedAt, d.Collection.ID = at, entriesCollectionID
	d.Collection.Ref = collection.Ref{Namespace: nsName, Name: name}
	d.Entry = e

	for i, tool := range collection.PlacementTools() {
		d.Rules = append(d.Rules, collection.Rule{
			CreatedAt: at, ID: "plr-" + tool, Namespace: nsName, Tool: tool, Project: star, Stack: star,
			CollectionID: entriesCollectionID, CollectionName: name, CreatedBy: "@server", Position: i + 1,
		})
	}

	var ns namespace.Namespace

	ns.Name = nsName

	return ns, d, e
}

func TestNamespaceDefaultEntriesGuards(t *testing.T) {
	t.Parallel()

	ns, d, e := entriesFixture(t)
	if got, err := namespaceDefaultEntries(ns, d, e); err != nil || len(got) != 1+len(d.Rules) {
		t.Fatalf("valid default: %d entries, err %v; want %d entries", len(got), err, 1+len(d.Rules))
	}

	tests := []struct {
		name   string
		change func(d *access.NamespaceDefault, e *audit.Entry)
	}{
		{"an entry in a namespace scope", func(_ *access.NamespaceDefault, e *audit.Entry) { e.Namespace = "acme" }},
		{"a collection ID that is not valid", func(d *access.NamespaceDefault, _ *audit.Entry) {
			d.Collection.ID = "../x"
			for i := range d.Rules {
				d.Rules[i].CollectionID = "../x"
			}
		}},
		{"a collection ID that is not valid and no rule", func(d *access.NamespaceDefault, _ *audit.Entry) {
			d.Collection.ID = "../x"
			d.Rules = nil
		}},
		{"a rule that is not valid", func(d *access.NamespaceDefault, _ *audit.Entry) { d.Rules[0].Tool = "bogus" }},
		{"a collection of another namespace", func(d *access.NamespaceDefault, _ *audit.Entry) {
			d.Collection.Ref.Namespace = "other"
		}},
		{"a rule of another namespace", func(d *access.NamespaceDefault, _ *audit.Entry) {
			d.Rules[0].Namespace = "other"
		}},
		{"a rule that names another collection", func(d *access.NamespaceDefault, _ *audit.Entry) {
			d.Rules[0].CollectionID = "col-fedcba9876543210"
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ns, d, e := entriesFixture(t)
			tc.change(d, &e)

			got, err := namespaceDefaultEntries(ns, d, e)
			if err == nil {
				t.Fatalf("namespaceDefaultEntries = %d entries, want a refusal", len(got))
			}
		})
	}
}
