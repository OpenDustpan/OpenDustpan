package owners_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/internal/graph/owners"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

type reader func([]objectcontext.Ref) ([]objectcontext.Entry, error)

func (r reader) Entries(_ context.Context, refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
	return r(refs)
}

func unit(id string) graph.Unit {
	return graph.Unit{Namespace: "acme", Tool: "opentofu", ID: id}
}

func row(ref objectcontext.Ref, source objectcontext.Source, values ...string) objectcontext.Entry {
	var entry objectcontext.Entry
	entry.Object = ref
	entry.Source = source
	entry.Fields.Owners = values
	entry.Fields.Summary = "private summary"
	entry.UpdatedBy = "user:private"
	return entry
}

func TestRead(t *testing.T) {
	t.Parallel()
	first, second, third, fourth, empty := unit("one"), unit("two"), unit("three"), unit("four"), unit("one")
	fourth.ID, fourth.Tool = first.ID, "pulumi"
	empty.Namespace = "other"
	ns := objectcontext.NamespaceRef(first.Namespace)
	collection := objectcontext.CollectionRef(first.Namespace, "private")
	blueprint := objectcontext.BlueprintRef(first.Namespace, "plan")
	chains := map[graph.Unit][]objectcontext.Ref{
		first:  {objectcontext.UnitRef(first), collection, ns},
		second: {objectcontext.UnitRef(second), collection, ns},
		third:  {objectcontext.UnitRef(third), blueprint, collection, ns},
		fourth: {objectcontext.UnitRef(fourth), ns},
		empty:  {objectcontext.UnitRef(empty), objectcontext.NamespaceRef(empty.Namespace)},
	}
	calls := 0
	store := reader(func(refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
		calls++
		if len(refs) != 9 {
			t.Fatalf("got %d references, want 9", len(refs))
		}
		return []objectcontext.Entry{
			row(ns, objectcontext.SourceAPI, "group:default"),
			row(blueprint, objectcontext.SourceAPI, "group:private"),
			row(collection, objectcontext.SourceAPI, "group:parent"),
			row(objectcontext.UnitRef(first), objectcontext.SourceOutput, "group:code", "user:ada"),
			row(objectcontext.UnitRef(first), objectcontext.SourceAPI, "group:shadow"),
			row(objectcontext.UnitRef(second), objectcontext.SourceOutput),
			row(objectcontext.UnitRef(second), objectcontext.SourceAPI, "group:api"),
		}, nil
	})
	want := map[graph.Unit][]string{
		first:  {"group:code", "user:ada"},
		second: {"group:api"},
		third:  {"group:parent"},
		fourth: {"group:default"},
		empty:  nil,
	}
	got, err := owners.Read(t.Context(), store, chains)
	if err != nil || calls != 1 || !reflect.DeepEqual(got, want) {
		t.Fatalf("Read = %v, %v in %d calls, want %v in one call", got, err, calls, want)
	}
}

func TestInvalidChains(t *testing.T) {
	t.Parallel()
	key := unit("one")
	ref := objectcontext.UnitRef(key)
	ns := objectcontext.NamespaceRef(key.Namespace)
	parent := objectcontext.CollectionRef(key.Namespace, "private")
	store := reader(func([]objectcontext.Ref) ([]objectcontext.Entry, error) {
		t.Fatal("unexpected lookup")
		return nil, nil
	})
	for name, chain := range map[string][]objectcontext.Ref{
		"empty":           nil,
		"no namespace":    {ref, parent},
		"wrong unit":      {objectcontext.UnitRef(unit("two")), ns},
		"wrong namespace": {ref, objectcontext.CollectionRef("other", "private"), ns},
		"invalid name":    {ref, objectcontext.CollectionRef(key.Namespace, "private/child"), ns},
		"duplicate":       {ref, parent, parent, ns},
		"order":           {ref, parent, objectcontext.BlueprintRef(key.Namespace, "plan"), ns},
	} {
		got, err := owners.Read(t.Context(), store, map[graph.Unit][]objectcontext.Ref{key: chain})
		if got != nil || !errors.Is(err, objectcontext.ErrInvalidObject) ||
			err.Error() != objectcontext.ErrInvalidObject.Error() {
			t.Errorf("%s: Read = %v, %v", name, got, err)
		}
	}

	bad := unit("")
	got, err := owners.Read(
		t.Context(),
		store,
		map[graph.Unit][]objectcontext.Ref{bad: {objectcontext.UnitRef(bad), ns}},
	)
	if got != nil || !errors.Is(err, objectcontext.ErrInvalidObject) {
		t.Errorf("invalid unit: %v, %v", got, err)
	}

	got, err = owners.Read(t.Context(), nil, map[graph.Unit][]objectcontext.Ref{key: {ref, ns}})
	if got != nil || !errors.Is(err, objectcontext.ErrMissingDependency) {
		t.Errorf("missing store: %v, %v", got, err)
	}
}

func TestInvalidRows(t *testing.T) {
	t.Parallel()
	key := unit("one")
	ref := objectcontext.UnitRef(key)
	ns := objectcontext.NamespaceRef(key.Namespace)
	api := row(ref, objectcontext.SourceAPI, "group:one")
	output := row(ref, objectcontext.SourceOutput, "group:two")
	for name, rows := range map[string][]objectcontext.Entry{
		"foreign":          {row(objectcontext.NamespaceRef("other"), objectcontext.SourceAPI, "group:private")},
		"source":           {row(ref, "private", "group:one")},
		"owner":            {row(ref, objectcontext.SourceAPI, "private\n")},
		"parent output":    {row(ns, objectcontext.SourceOutput, "group:private")},
		"duplicate API":    {api, api},
		"duplicate output": {output, output},
	} {
		store := reader(func([]objectcontext.Ref) ([]objectcontext.Entry, error) { return rows, nil })
		got, err := owners.Read(t.Context(), store, map[graph.Unit][]objectcontext.Ref{key: {ref, ns}})
		if got != nil || !errors.Is(err, objectcontext.ErrInvalidContext) ||
			err.Error() != objectcontext.ErrInvalidContext.Error() {
			t.Errorf("%s: Read = %v, %v", name, got, err)
		}
	}
}

func fullBatch() map[graph.Unit][]objectcontext.Ref {
	chains := make(map[graph.Unit][]objectcontext.Ref)
	ns := objectcontext.NamespaceRef("acme")
	for i := range graph.MaxBatch {
		key := unit(fmt.Sprintf("ws-%d", i))
		chains[key] = []objectcontext.Ref{objectcontext.UnitRef(key), ns}
	}

	return chains
}

func TestSharedParentAcrossBatches(t *testing.T) {
	t.Parallel()
	chains := fullBatch()
	ns := objectcontext.NamespaceRef("acme")
	storeOK := reader(func(refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
		if slices.Contains(refs, ns) {
			return []objectcontext.Entry{row(ns, objectcontext.SourceAPI, "group:shared")}, nil
		}
		return nil, nil
	})
	all, err := owners.Read(t.Context(), storeOK, chains)
	if err != nil || len(all) != len(chains) {
		t.Fatalf("Read returned %d results, %v", len(all), err)
	}
	for key := range chains {
		if !slices.Equal(all[key], []string{"group:shared"}) {
			t.Fatalf("missing shared owner for %v", key)
		}
	}
}

func TestBatchFailure(t *testing.T) {
	t.Parallel()
	chains := fullBatch()
	ns := objectcontext.NamespaceRef("acme")
	var sizes []int
	store := reader(func(refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
		sizes = append(sizes, len(refs))
		if len(sizes) > 1 {
			return nil, fmt.Errorf("private failure: %w", context.Canceled)
		}
		return []objectcontext.Entry{row(ns, objectcontext.SourceAPI, "group:one")}, nil
	})
	got, err := owners.Read(t.Context(), store, chains)
	if got != nil || !errors.Is(err, owners.ErrRead) || err.Error() != owners.ErrRead.Error() ||
		!slices.Equal(sizes, []int{objectcontext.MaxBatch, 1}) {
		t.Fatalf("late failure: %v, %v, sizes %v", got, err, sizes)
	}

	extra := unit("extra")
	chains[extra] = []objectcontext.Ref{objectcontext.UnitRef(extra), ns}
	sizes = nil
	got, err = owners.Read(t.Context(), store, chains)
	if got != nil || !errors.Is(err, graph.ErrInvalidQuery) || len(sizes) != 0 {
		t.Fatalf("oversize: %v, %v, sizes %v", got, err, sizes)
	}
}

func TestRowFromPreviousBatch(t *testing.T) {
	t.Parallel()
	chains := fullBatch()
	ns := objectcontext.NamespaceRef("acme")
	stale := reader(func(refs []objectcontext.Ref) ([]objectcontext.Entry, error) {
		if !slices.Contains(refs, ns) {
			return []objectcontext.Entry{row(ns, objectcontext.SourceAPI, "group:private")}, nil
		}
		return nil, nil
	})
	got, err := owners.Read(t.Context(), stale, chains)
	if got != nil || !errors.Is(err, objectcontext.ErrInvalidContext) {
		t.Fatalf("row from another batch: %v, %v", got, err)
	}
}
