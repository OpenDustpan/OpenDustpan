package profile

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// oneNamespace is a namespace store that answers each read of a namespace.
type oneNamespace struct{ namespace.Store }

func (oneNamespace) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	var ns namespace.Namespace

	return ns, nil
}

// keptEntries is an audit store that keeps the entries.
type keptEntries struct {
	audit.Store

	entries []audit.Entry
}

func (k *keptEntries) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	k.entries = append(k.entries, e)

	return e, nil
}

// TestResolveReadsRefusesAComputedName gives resolveReads a document that no parser
// checked, with a read of a computed name. The check refuses it with one entry, and
// does not rely on the parser.
func TestResolveReadsRefusesAComputedName(t *testing.T) {
	t.Parallel()

	var (
		s    Service
		a    Actor
		doc  Document
		node yaml.Node
	)

	kept := &keptEntries{Store: nil, entries: nil}
	s.namespaces, s.audit = oneNamespace{Store: nil}, kept
	s.now, s.logger = time.Now, slog.New(slog.DiscardHandler)

	if err := yaml.Unmarshal([]byte("values:\n  x: \"${ profiles[values.name] }\"\n"), &node); err != nil {
		t.Fatalf("parse: %v", err)
	}

	doc.root = node.Content[0]

	_, err := s.resolveReads(
		t.Context(),
		&a,
		readsJob{ns: "acme", id: "prf-1", name: "app", doc: &doc, before: nil, rev: 0},
	)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("resolveReads = %v, want ErrInvalid", err)
	}

	if len(kept.entries) != 1 || kept.entries[0].Outcome != audit.OutcomeFailure {
		t.Errorf("entries = %+v, want one with the outcome failure", kept.entries)
	}
}
