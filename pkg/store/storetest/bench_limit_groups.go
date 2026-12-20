package storetest

import (
	"context"
	"fmt"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/limitgroups"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// LimitGroupsBenchStore is every port that BenchLimitGroups needs: the gate
// store, the namespaces of the scopes of the access limits, and the groups.
type LimitGroupsBenchStore interface {
	gate.Store
	namespace.Store
	principal.GroupStore
}

// benchLimitCounts returns the counts of access limits that BenchLimitGroups
// measures.
func benchLimitCounts() []int {
	return []int{10, 100, 1000}
}

// benchLimitGroup is the ID of the group whose change BenchLimitGroups
// measures. No access limit names it.
const benchLimitGroup = "grp-bench"

// BenchLimitGroups measures the group guard of a group change over many
// access limits: one limitgroups.Reader.LimitLiftedBy for an add of a member
// to a group, with 10, 100 and 1000 access limits of the installation. Each
// limit names another group in an unless clause, so the guard reads and
// parses every limit and lifts none: the worst case of the read. A namespace
// holds at most gate.MaxAccessLimitsPerScope limits, so the limits spread over
// as many namespaces as they need.
func BenchLimitGroups(b *testing.B, s LimitGroupsBenchStore) {
	b.Helper()

	ctx := b.Context()

	g := principal.Group{
		CreatedAt: now(), UpdatedAt: now(), ID: benchLimitGroup, Name: "Bench", Description: "",
		Source: principal.SourceLocal, MemberCount: 0, ClosedToIdentityProvider: false,
	}
	if err := s.CreateGroup(ctx, g, ServerChange(now(), "group:"+benchLimitGroup)); err != nil {
		b.Fatalf("create group: %v", err)
	}

	reader := limitgroups.New(s, s)
	seeded := 0

	var fence namespace.Fence

	for _, count := range benchLimitCounts() {
		for ; seeded < count; seeded++ {
			if seeded%gate.MaxAccessLimitsPerScope == 0 {
				fence = benchLimitNamespace(ctx, b, s, seeded/gate.MaxAccessLimitsPerScope)
			}

			benchPutLimit(ctx, b, s, fence, seeded)
		}

		b.Run(fmt.Sprintf("limits=%d", count), func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				_, lifted, err := reader.LimitLiftedBy(b.Context(), benchLimitGroup, "", principal.GroupChangeAddMember)
				if err != nil || lifted {
					b.Fatalf("LimitLiftedBy = %v, %v; want no lift and no error", lifted, err)
				}
			}
		})
	}
}

// benchLimitNamespace creates the namespace number n of the benchmark and
// returns its fence.
func benchLimitNamespace(ctx context.Context, b *testing.B, s LimitGroupsBenchStore, n int) namespace.Fence {
	b.Helper()

	ns := namespace.Namespace{
		ID: namespace.NewID(), CreatedAt: gateTime(), Name: namespace.Name(fmt.Sprintf("bench-%03d", n)),
		PrimaryInstallation: "eu-west", FailoverVersion: 1,
		Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err := s.CreateNamespace(ctx, ns); err != nil {
		b.Fatalf("create namespace %s: %v", ns.Name, err)
	}

	return ns.Fence()
}

// benchPutLimit stores the access limit number n at the namespace of fence.
// Its unless clause names a group that is not benchLimitGroup.
func benchPutLimit(ctx context.Context, b *testing.B, s LimitGroupsBenchStore, fence namespace.Fence, n int) {
	b.Helper()

	l := gate.AccessLimit{
		Scope: gate.NamespaceScope(fence.Namespace), ID: gate.ID(fmt.Sprintf("limit-%04d", n)), Version: 0,
		Policy: fmt.Sprintf(
			`forbid (principal, action, resource) unless { principal in OpenDustpan::Group::"grp-other-%04d" };`, n,
		),
	}

	e := gateEntry(fence.Namespace, "namespace:manage-gates")
	if _, err := s.AccessLimits().Put(ctx, l, 0, fence, e); err != nil {
		b.Fatalf("put access limit %d: %v", n, err)
	}
}
