package storetest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/objectcontext"
	"opendustpan.org/opendustpan/pkg/objectcontext/objectcontexttest"
)

// CheckContextQueries counts the SQL statements of each Entries call.
func CheckContextQueries(ctx context.Context, t *testing.T, h objectcontexttest.Harness, statements *[]string) {
	t.Helper()
	a, b := objectcontext.NamespaceRef("acme"), objectcontext.NamespaceRef("beta")
	missing := objectcontext.NamespaceRef("absent")
	col := objectcontext.CollectionRef("acme", "absent")
	first, second := seedContext(ctx, t, h, a), seedContext(ctx, t, h, b)
	h.Collection(t, "acme", "web")
	web := objectcontext.CollectionRef("acme", "web")

	for _, tc := range []struct {
		name                           string
		refs                           []objectcontext.Ref
		want                           []objectcontext.Entry
		namespaces, collections, lists int
	}{
		{"repeated", []objectcontext.Ref{a, col, col, a}, []objectcontext.Entry{first, first}, 1, 2, 2},
		{"collection", []objectcontext.Ref{web, a, web}, []objectcontext.Entry{first}, 1, 2, 3},
		{"missing", []objectcontext.Ref{missing, missing}, nil, 1, 0, 0},
		{"mixed", []objectcontext.Ref{a, missing, b, a, missing}, []objectcontext.Entry{first, second, first}, 3, 0, 3},
	} {
		*statements = nil
		got, err := h.Store.Entries(ctx, tc.refs)
		if err != nil {
			t.Fatalf("%s: Entries: %v", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: Entries did not return the expected entries in order", tc.name)
		}
		sql := strings.Join(*statements, " ")
		for query, want := range map[string]int{"GetNamespaceID": tc.namespaces, "GetCollection": tc.collections, "ListObjectContext": tc.lists} {
			if n := strings.Count(sql, "-- name: "+query+" "); n != want {
				t.Errorf("%s: %s ran %d times, want %d", tc.name, query, n, want)
			}
		}
	}
	*statements = nil
	bad := a
	bad.Name = "extra"
	got, err := h.Store.Entries(ctx, []objectcontext.Ref{a, bad})
	if !errors.Is(err, objectcontext.ErrInvalidObject) || got != nil || len(*statements) != 0 {
		t.Errorf("invalid batch: got %d entries and %d statements, error %v", len(got), len(*statements), err)
	}
}

func seedContext(
	ctx context.Context,
	t *testing.T,
	h objectcontexttest.Harness,
	ref objectcontext.Ref,
) objectcontext.Entry {
	t.Helper()
	fence := h.Namespace(t, ref.Namespace.String())
	p := objectcontext.Patch{Summary: new(ref.Namespace.String()), Runbook: nil, OnCall: nil, Owners: nil, Links: nil}
	const timestamp = 1_800_000_000_000
	e := audit.Entry{
		At: time.UnixMilli(timestamp).UTC(), Namespace: ref.Namespace, Subject: "user:ada", IDPSubject: "",
		TokenID: "", Action: "unit:set-context", Object: ref.Key(), Version: "", ValuePath: "",
		ValueCount: nil, SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", PrevHash: "", Hash: "", Sequence: 0, Changes: nil,
		ObjectID: "", FenceVersion: 0,
		Reason:        "",
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
	got, err := h.Store.SetAPI(ctx, ref, p, "user:ada", fence, e)
	if err != nil {
		t.Fatalf("SetAPI: %v", err)
	}
	return got
}
