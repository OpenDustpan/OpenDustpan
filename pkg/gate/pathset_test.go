package gate_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// pathSetStore implements the path set port of a gate.Store and records each
// write. Any other call panics.
type pathSetStore struct {
	gate.Store

	writes []write
	stored *gate.PathSet
}

type recordedPathSets struct {
	gate.Objects[gate.PathSet]

	store *pathSetStore
}

func (s *pathSetStore) PathSets() gate.Objects[gate.PathSet] {
	return recordedPathSets{Objects: nil, store: s}
}

func (r recordedPathSets) Put(
	_ context.Context, p gate.PathSet, prev int64, f namespace.Fence, e audit.Entry,
) (int64, error) {
	r.store.stored = &p
	r.store.writes = append(r.store.writes, write{fence: f, entry: e, prev: prev})

	return prev + 1, nil
}

func (r recordedPathSets) Get(context.Context, gate.Scope, gate.ID) (gate.PathSet, error) {
	if r.store.stored == nil {
		return gate.PathSet{}, gate.ErrNotFound
	}

	return *r.store.stored, nil
}

func (r recordedPathSets) List(context.Context, gate.Scope) ([]gate.PathSet, error) {
	if r.store.stored == nil {
		return nil, nil
	}

	return []gate.PathSet{*r.store.stored}, nil
}

func (r recordedPathSets) Delete(_ context.Context, ref gate.ObjectRef, f namespace.Fence, e audit.Entry) error {
	r.store.writes = append(r.store.writes, write{fence: f, entry: e, prev: ref.Version})

	return nil
}

func newPathSetService(t *testing.T) (*gate.ConfigService, *pathSetStore) {
	t.Helper()

	st := &pathSetStore{Store: nil, writes: nil, stored: nil}

	svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store: st, Namespaces: fakeNamespaces{}, Approvers: fakeGroups{}, Users: nil,
		Engine:      &fakeEngine{Engine: nil, diags: nil, err: nil, membershipErr: nil, checks: nil, schema: nil},
		LimitGroups: allowReach, Managers: nil, Fresh: nil, Now: configNow,
	})
	if err != nil {
		t.Fatalf("NewConfigService() = %v", err)
	}

	return svc, st
}

func pathSet(scope gate.Scope, id gate.ID, globs ...string) gate.PathSet {
	return gate.PathSet{Scope: scope, ID: id, Version: 0, Globs: globs}
}

// numberedGlobs returns n different globs of size bytes each.
func numberedGlobs(n, size int) []string {
	out := make([]string, 0, n)

	for i := range n {
		name := fmt.Sprintf("g%03d", i)
		out = append(out, name+strings.Repeat("a", size-len(name)))
	}

	return out
}

// TestPathSetValidation is the table of hostile path sets of the validation:
// each row is refused with its sentinel, and the message names the bad glob.
func TestPathSetValidation(t *testing.T) {
	t.Parallel()

	const id = gate.ID("network")

	acme := gate.NamespaceScope("acme")

	refused := map[string]struct {
		set  gate.PathSet
		want error
		text string
	}{
		"no glob":  {pathSet(acme, id), gate.ErrInvalid, "1 to 64"},
		"65 globs": {pathSet(acme, id, numberedGlobs(65, 4)...), gate.ErrInvalid, "holds 65"},
		"one byte over": {
			pathSet(acme, id, append(numberedGlobs(63, 128), strings.Repeat("b", 129))...),
			gate.ErrLimit,
			"8193",
		},
		"empty ID":               {pathSet(acme, "", "a"), gate.ErrInvalid, ""},
		"upper-case ID":          {pathSet(acme, "Network", "a"), gate.ErrInvalid, ""},
		"ID with a slash":        {pathSet(acme, "a/b", "a"), gate.ErrInvalid, ""},
		"ID with SQL text":       {pathSet(acme, "a'; DROP TABLE x;--", "a"), gate.ErrInvalid, ""},
		"repeated glob":          {pathSet(acme, id, "a/**", "b", "a/**"), gate.ErrInvalid, "globs[2]"},
		"empty glob":             {pathSet(acme, id, "a", ""), gate.ErrInvalid, "globs[1]"},
		"absolute glob":          {pathSet(acme, id, "/etc/passwd"), gate.ErrInvalid, "empty segment"},
		"trailing slash":         {pathSet(acme, id, "modules/"), gate.ErrInvalid, "empty segment"},
		"double slash":           {pathSet(acme, id, "a//b"), gate.ErrInvalid, "empty segment"},
		"parent segment":         {pathSet(acme, id, "a/../b"), gate.ErrInvalid, "segment . or .."},
		"dot segment":            {pathSet(acme, id, "./a"), gate.ErrInvalid, "segment . or .."},
		"backslash":              {pathSet(acme, id, `a\b`), gate.ErrInvalid, "holds one of"},
		"character class":        {pathSet(acme, id, "a[bc]"), gate.ErrInvalid, "holds one of"},
		"alternatives":           {pathSet(acme, id, "a.{tf,go}"), gate.ErrInvalid, "holds one of"},
		"negation":               {pathSet(acme, id, "!docs/**"), gate.ErrInvalid, "holds one of"},
		"part-segment stars":     {pathSet(acme, id, "a/**.tf"), gate.ErrInvalid, "whole segment"},
		"three stars":            {pathSet(acme, id, "a/***"), gate.ErrInvalid, "whole segment"},
		"line break":             {pathSet(acme, id, "a\nb"), gate.ErrInvalid, "control character"},
		"NUL":                    {pathSet(acme, id, "a\x00b"), gate.ErrInvalid, "control character"},
		"zero-width space":       {pathSet(acme, id, "a\u200bb"), gate.ErrInvalid, "hidden character"},
		"right-to-left override": {pathSet(acme, id, "a\u202eb"), gate.ErrInvalid, "hidden character"},
		"line separator":         {pathSet(acme, id, "a\u2028b"), gate.ErrInvalid, "hidden character"},
		"DEL":                    {pathSet(acme, id, "a\x7fb"), gate.ErrInvalid, "hidden character"},
		"replacement":            {pathSet(acme, id, "a\ufffdb"), gate.ErrInvalid, "U+FFFD"},
		"one closing bracket":    {pathSet(acme, id, "a]b"), gate.ErrInvalid, "holds one of"},
		"one closing brace":      {pathSet(acme, id, "a}b"), gate.ErrInvalid, "holds one of"},
		"text that is no UTF8":   {pathSet(acme, id, "a\xffb"), gate.ErrInvalid, "UTF-8"},
	}

	for name, tt := range refused {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := tt.set.Validate()
			if !errors.Is(err, tt.want) || !strings.Contains(err.Error(), tt.text) {
				t.Errorf("Validate() = %v, want %v with the text %q", err, tt.want, tt.text)
			}
		})
	}

	accepted := map[string]gate.PathSet{
		"one glob":        pathSet(acme, id, "modules/net/**"),
		"64 globs, 8 KiB": pathSet(acme, id, numberedGlobs(64, 128)...),
		"all wildcards":   pathSet(acme, id, "**", "*", "?", "**/*.tf", "a/**/b?.tf"),
		"plain text":      pathSet(acme, id, "a b'; DROP TABLE x;--", "日本/**", "...", ".github/**"),
	}

	for name, set := range accepted {
		if err := set.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", name, err)
		}
	}
}

// TestPathSetServiceRefusesBeforeTheStore proves the validation of the service
// alone: the store double checks nothing, and a refused put does not reach it.
func TestPathSetServiceRefusesBeforeTheStore(t *testing.T) {
	t.Parallel()

	acme := gate.NamespaceScope("acme")

	for name, tt := range map[string]struct {
		set    gate.PathSet
		reason string
		want   error
	}{
		"bad glob":          {pathSet(acme, "network", "../x"), "", gate.ErrInvalid},
		"bad reason":        {pathSet(acme, "network", "x"), "a\nb", gate.ErrInvalid},
		"empty scope":       {pathSet(gate.Scope{}, "network", "x"), "", gate.ErrInvalid},
		"profile scope":     {pathSet(profileScope(t), "network", "x"), "", gate.ErrInvalid},
		"unknown namespace": {pathSet(gate.NamespaceScope("beta"), "network", "x"), "", namespace.ErrNotFound},
	} {
		svc, st := newPathSetService(t)

		if _, err := svc.PutPathSet(t.Context(), tt.set, 0, tt.reason, callerEntry()); !errors.Is(err, tt.want) {
			t.Errorf("%s: PutPathSet() = %v, want %v", name, err, tt.want)
		}

		if len(st.writes) != 0 {
			t.Errorf("%s: the store got %d writes, want 0", name, len(st.writes))
		}
	}

	svc, st := newPathSetService(t)

	ref := gate.ObjectRef{Scope: acme, ID: "network", Version: 1}
	if err := svc.DeletePathSet(t.Context(), ref, "a\nb", callerEntry()); !errors.Is(err, gate.ErrInvalid) {
		t.Errorf("DeletePathSet(bad reason) = %v, want ErrInvalid", err)
	}

	if len(st.writes) != 0 {
		t.Error("the refused delete reached the store")
	}
}

// TestPathSetServiceReads proves that a list and a read need a scope that holds
// path sets and a namespace that exists.
func TestPathSetServiceReads(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	for name, tt := range map[string]struct {
		scope gate.Scope
		want  error
	}{
		"empty scope":       {gate.Scope{}, gate.ErrInvalid},
		"profile scope":     {profileScope(t), gate.ErrInvalid},
		"unknown namespace": {gate.NamespaceScope("beta"), namespace.ErrNotFound},
	} {
		svc, st := newPathSetService(t)
		st.stored = &gate.PathSet{Scope: tt.scope, ID: "network", Version: 1, Globs: []string{"x"}}

		if _, err := svc.PathSets(ctx, tt.scope); !errors.Is(err, tt.want) {
			t.Errorf("%s: PathSets() = %v, want %v", name, err, tt.want)
		}

		if _, err := svc.PathSet(ctx, tt.scope, "network"); !errors.Is(err, tt.want) {
			t.Errorf("%s: PathSet() = %v, want %v", name, err, tt.want)
		}
	}
}

// TestPathSetServiceEntries proves the fence, the entry and the version of each
// write at a namespace and at the installation.
func TestPathSetServiceEntries(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		scope                     gate.Scope
		set, remove, object       string
		wantNamespace, wantFenced namespace.Name
	}{
		{
			gate.NamespaceScope("acme"), gate.AuditSetPathSet, gate.AuditDeletePathSet,
			"namespace/acme/path-sets/network", "acme", "acme",
		},
		{
			gate.InstallationScope(), gate.AuditInstallationSetPathSet, gate.AuditInstallationDeletePathSet,
			"installation/path-sets/network", audit.ServerScope, "",
		},
	} {
		st := putAndDeletePathSet(t, tt.scope)

		for i, want := range []struct{ action, reason string }{{tt.set, "new module"}, {tt.remove, "module gone"}} {
			e := &st.writes[i].entry
			checkPathSetEntry(t, e, want.action, want.reason)

			if e.Object != tt.object || e.Namespace != tt.wantNamespace {
				t.Errorf(
					"write %d: object %q, namespace %q; want %q, %q",
					i,
					e.Object,
					e.Namespace,
					tt.object,
					tt.wantNamespace,
				)
			}

			if fence := st.writes[i].fence; fence.Namespace != tt.wantFenced {
				t.Errorf("write %d: fence %+v, want the namespace %q", i, fence, tt.wantFenced)
			}
		}
	}
}

// putAndDeletePathSet replaces and deletes the path set network of scope, each
// with a reason, and returns the store that got the two writes.
func putAndDeletePathSet(t *testing.T, scope gate.Scope) *pathSetStore {
	t.Helper()

	svc, st := newPathSetService(t)

	got, err := svc.PutPathSet(t.Context(), pathSet(scope, "network", "a/**"), 2, "new module", callerEntry())
	if err != nil || got.Version != 3 {
		t.Fatalf("PutPathSet() = %+v, %v; want version 3", got, err)
	}

	ref := gate.ObjectRef{Scope: scope, ID: "network", Version: 3}
	if err = svc.DeletePathSet(t.Context(), ref, "module gone", callerEntry()); err != nil {
		t.Fatalf("DeletePathSet() = %v", err)
	}

	if len(st.writes) != 2 {
		t.Fatalf("the store got %d writes, want 2", len(st.writes))
	}

	return st
}

// checkPathSetEntry checks the entry e of a write of a path set.
func checkPathSetEntry(t *testing.T, e *audit.Entry, action, reason string) {
	t.Helper()

	if e.Action != action {
		t.Errorf("the entry has the action %q, want %q", e.Action, action)
	}

	if !strings.Contains(fmt.Sprintf("%+v", e.Changes), reason) {
		t.Errorf("the changes %+v of %s do not hold the reason %q", e.Changes, action, reason)
	}
}

// TestPathSetServiceRefusesTheScopeFirst proves that a write at a scope that
// holds no path set names the scope, before any other fault of the path set.
func TestPathSetServiceRefusesTheScopeFirst(t *testing.T) {
	t.Parallel()

	svc, st := newPathSetService(t)

	_, err := svc.PutPathSet(t.Context(), pathSet(gate.Scope{}, "network"), 0, "", callerEntry())
	if !errors.Is(err, gate.ErrInvalid) || !strings.Contains(err.Error(), "scope") {
		t.Errorf("PutPathSet() at the empty scope = %v, want an error that names the scope", err)
	}

	if len(st.writes) != 0 {
		t.Error("the refused write reached the store")
	}
}

// TestPathSetErrorIsShort proves that a refusal quotes a part of a long glob.
func TestPathSetErrorIsShort(t *testing.T) {
	t.Parallel()

	twice := strings.Repeat("é", gate.MaxPathSetBytes/4)

	for name, globs := range map[string][]string{
		"hidden characters": {strings.Repeat("\x01", 8000)},
		"the same glob":     {twice, twice},
	} {
		err := pathSet(gate.NamespaceScope("acme"), "x", globs...).Validate()
		if err == nil || !errors.Is(err, gate.ErrInvalid) {
			t.Fatalf("%s: Validate() = %v, want ErrInvalid", name, err)
		}

		if size := len(err.Error()); size > 2048 {
			t.Errorf("%s: the error has %d bytes, want at most 2048", name, size)
		}
	}
}
