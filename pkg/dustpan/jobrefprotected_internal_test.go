package dustpan

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/source"
)

// errFilterStoreDown is the error of a source filter store that is down.
var errFilterStoreDown = errors.New("the source filter store is down")

// failFilters is a source.Filters that fails every Filter call.
type failFilters struct{ err error }

func (f failFilters) Filter(_ context.Context, _ namespace.Name) (source.Filter, error) {
	return source.Filter{}, f.err
}

func (f failFilters) SetFilter(
	context.Context, namespace.Name, source.Filter, namespace.Fence, audit.Entry,
) error {
	return f.err
}

// namespaceFilters is a source.Filters over a map of namespaces.
type namespaceFilters map[namespace.Name]source.Filter

func (f namespaceFilters) Filter(_ context.Context, ns namespace.Name) (source.Filter, error) {
	got, ok := f[ns]
	if !ok {
		return source.Filter{}, namespace.ErrNotFound
	}

	return got, nil
}

func (f namespaceFilters) SetFilter(
	context.Context, namespace.Name, source.Filter, namespace.Fence, audit.Entry,
) error {
	return nil
}

// protectedFilter returns a source filter that protects the branches.
func protectedFilter(branches ...string) source.Filter {
	return source.Filter{
		Submodules:        nil,
		LargeFiles:        nil,
		FailOnDenied:      false,
		ProtectedBranches: branches,
	}
}

// TestJobRefProtectedAdapter proves that the adapter reads the filter of the
// namespace and answers true for a listed branch and false for another.
func TestJobRefProtectedAdapter(t *testing.T) {
	t.Parallel()

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	a := jobRefProtected{filters: namespaceFilters{ns: protectedFilter("main")}}

	for ref, want := range map[string]bool{"main": true, "feature/x": false, "": false} {
		got, err := a.RefProtected(t.Context(), ns, ref)
		if err != nil {
			t.Fatalf("RefProtected(%q) = %v, want no error", ref, err)
		}

		if got != want {
			t.Errorf("RefProtected(%q) = %v, want %v", ref, got, want)
		}
	}
}

func TestJobRefProtectedAdapter_HostileInput(t *testing.T) {
	t.Parallel()

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	other, err := namespace.ParseName("other")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	t.Run("an unreadable filter returns an error", func(t *testing.T) {
		t.Parallel()

		a := jobRefProtected{filters: failFilters{err: errFilterStoreDown}}

		_, err := a.RefProtected(context.Background(), ns, "main")
		if err == nil {
			t.Fatal("RefProtected = nil error, want an error: an unreadable filter refuses the start")
		}
	})

	t.Run("a filter of another namespace does not count", func(t *testing.T) {
		t.Parallel()

		filters := namespaceFilters{
			ns:    protectedFilter("feature"),
			other: protectedFilter("main"),
		}
		a := jobRefProtected{filters: filters}

		got, err := a.RefProtected(context.Background(), ns, "main")
		if err != nil {
			t.Fatalf("RefProtected = %v, want no error", err)
		}

		if got {
			t.Error("RefProtected = true, want false: the filter of another namespace does not count")
		}
	})

	t.Run("a glob name does not match", func(t *testing.T) {
		t.Parallel()

		filters := namespaceFilters{
			ns: protectedFilter("release/*"),
		}
		a := jobRefProtected{filters: filters}

		got, err := a.RefProtected(context.Background(), ns, "release/1")
		if err != nil {
			t.Fatalf("RefProtected = %v, want no error", err)
		}

		if got {
			t.Error("RefProtected = true, want false: a glob name does not match")
		}
	})
}

// TestSetJobRefProtectedWiring proves that the job service config gets the
// port of the source filters when the settings hold them, and keeps no port
// when they do not.
func TestSetJobRefProtectedWiring(t *testing.T) {
	t.Parallel()

	ns, err := namespace.ParseName("acme")
	if err != nil {
		t.Fatalf("ParseName = %v", err)
	}

	t.Run("filters set the port", func(t *testing.T) {
		t.Parallel()

		var c job.ServiceConfig

		cfg := new(settings)
		cfg.sourceFilters = namespaceFilters{ns: protectedFilter("main")}

		setJobRefProtected(&c, cfg)

		if c.RefProtected == nil {
			t.Fatal("RefProtected = nil, want the port of the source filters")
		}

		for ref, want := range map[string]bool{"main": true, "feature/x": false} {
			got, err := c.RefProtected.RefProtected(t.Context(), ns, ref)
			if err != nil || got != want {
				t.Errorf("RefProtected(%q) = %v, %v, want %v", ref, got, err, want)
			}
		}
	})

	t.Run("no filters keep no port", func(t *testing.T) {
		t.Parallel()

		var c job.ServiceConfig

		setJobRefProtected(&c, new(settings))

		if c.RefProtected != nil {
			t.Error("RefProtected is set, want nil with no source filters")
		}
	})
}
