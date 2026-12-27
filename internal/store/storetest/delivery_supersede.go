package storetest

import (
	"errors"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// Supersession runs the statement inside the transaction that publishes the version.
type Supersession struct {
	Seed  func(query string, args ...any)
	Count func(query string, args ...any) int
	Write func(lock namespace.Fence, actual, expected Publication, abort error) (int64, error)
}

// Publication names the publication the statement expects to find.
type Publication struct {
	Fence    namespace.Fence
	Source   string
	Version  string
	At       int64
	Nonfinal string
}

var errSupersessionRollback = errors.New("stop after supersession")

const (
	priorVersion       = "v-old"
	priorTarget        = "target-publish"
	priorActor         = "actor-publish"
	supersedeSource    = "source-publish"
	supersedeVersion   = "v-new"
	supersedeAt        = 500
	supersedeNamespace = "ns-publish"
)

func previousDeliveries() [][]any {
	// The first row has a live claim and an outage. The second keeps
	// malformed trigger fields, a starter that no pending row can have and a
	// later wall time after a clock rollback.
	return [][]any{
		{
			supersedeNamespace, "a", supersedeSource, priorVersion, priorTarget, priorActor,
			deliveryPending, jobLimit, "unit", 16, "", "", "", 100, 0, 3, 900, "claim-a", 200, 300,
		},
		{
			supersedeNamespace, "", supersedeSource, priorVersion, "", "bad actor",
			deliveryPending, "", "", 0, "", "worker", "", 600, 0, 0, 600, "", 0, 0,
		},
	}
}

func retainedDeliveries() [][]any {
	return [][]any{
		{
			supersedeNamespace, "a", supersedeSource, supersedeVersion, priorTarget, priorActor,
			deliveryPending, "", "", 0, "", "", "", 100, 0, 0, 100, "", 0, 0,
		},
		{
			supersedeNamespace, "empty-source", "", priorVersion, priorTarget, priorActor,
			deliveryPending, "", "", 0, "", "", "", 100, 0, 0, 100, "", 0, 0,
		},
		{
			remoteNamespace, "a", supersedeSource, priorVersion, priorTarget, priorActor,
			deliveryPending, "", "", 0, "", "", "", 100, 0, 0, 100, "", 0, 0,
		},
		{
			supersedeNamespace, "sibling", "other-source", priorVersion, priorTarget, priorActor,
			deliveryPending, "", "", 0, "", "", "", 100, 0, 0, 100, "", 0, 0,
		},
		{
			supersedeNamespace, endedName, supersedeSource, priorVersion, priorTarget, priorActor,
			"refused", "job.invalid", "", 0, "", "", "", 100, 400, 1, 0, "", 0, 0,
		},
	}
}

func supersededDeliveries() [][]any {
	return [][]any{
		{
			supersedeNamespace, "a", supersedeSource, priorVersion, priorTarget, priorActor,
			deliverySuperseded, "", "", 0, "", "", supersedeVersion, 100, supersedeAt, 3, 0, "", 200, 300,
		},
		{
			supersedeNamespace, "", supersedeSource, priorVersion, "", "bad actor",
			deliverySuperseded, "", "", 0, "", "", supersedeVersion, 600, supersedeAt, 0, 0, "", 0, 0,
		},
	}
}

// Check verifies isolation, atomic rollback, claim invalidation and replay.
func (f Supersession) Check(t *testing.T) {
	t.Helper()
	f.Seed(`INSERT INTO namespaces(name,id,primary_installation,failover_version,created_at_ms)
 VALUES ('publish-team','ns-publish','eu-west',1,1),('remote-team','ns-remote','eu-west',1,1)`)
	for _, row := range append(previousDeliveries(), retainedDeliveries()...) {
		f.Seed(insertDelivery, row...)
	}
	before := f.Count("SELECT count(*) FROM audit_entries")
	lock := namespace.Fence{Namespace: "publish-team", FailoverVersion: 1}
	p := Publication{Fence: lock, Source: supersedeSource, Version: supersedeVersion, At: supersedeAt, Nonfinal: ""}
	f.reject(t, p)
	stop := errSupersessionRollback
	if n, err := f.Write(lock, p, p, stop); n != 2 || !errors.Is(err, stop) {
		t.Fatalf("rollback: changed %d, error %v", n, err)
	}
	f.expect(t, previousDeliveries(), before)
	if f.Count("SELECT count(*) FROM unit_state WHERE unit_id=$1", p.Source) != 0 {
		t.Fatal("rolled back transaction left the publication")
	}
	for _, want := range []int64{2, 0} {
		if n, err := f.Write(lock, p, p, nil); n != want || err != nil {
			t.Fatalf("changed %d, want %d, error %v", n, want, err)
		}
		f.expect(t, supersededDeliveries(), before)
	}
}

func (f Supersession) reject(t *testing.T, p Publication) {
	t.Helper()
	stale := p.Fence
	stale.FailoverVersion++
	if _, err := f.Write(stale, p, p, nil); !errors.Is(err, namespace.ErrFenced) {
		t.Fatal("stale fence reached the publication")
	}
	stop := errSupersessionRollback
	for _, change := range []func(*Publication){
		func(v *Publication) { v.Nonfinal = "v-locked" },
		func(v *Publication) { v.Version = "" },
		func(v *Publication) { v.Source = "" },
	} {
		bad := p
		change(&bad)
		if n, err := f.Write(p.Fence, bad, bad, stop); n != 0 || !errors.Is(err, stop) {
			t.Fatalf("unexpected supersession for invalid state %v: changed %d, error %v", bad, n, err)
		}
	}
	for _, change := range []func(*Publication){
		func(v *Publication) { v.Fence = stale },
		func(v *Publication) { v.Fence.Namespace = "remote-team" },
		func(v *Publication) { v.Source = "other-source" },
		func(v *Publication) { v.Version = "v-wrong" },
		func(v *Publication) { v.At++ },
	} {
		bad := p
		change(&bad)
		if n, err := f.Write(p.Fence, p, bad, stop); n != 0 || !errors.Is(err, stop) {
			t.Fatalf("unexpected supersession for %v: changed %d, error %v", bad, n, err)
		}
	}
}

func (f Supersession) expect(t *testing.T, changed [][]any, before int) {
	t.Helper()
	rows := slices.Concat(changed, retainedDeliveries())
	for i, row := range rows {
		if f.Count(matchDelivery, row...) != 1 {
			t.Fatalf("wrong delivery at index %d", i)
		}
	}
	if f.Count("SELECT count(*) FROM follows_deliveries") != len(rows) ||
		f.Count("SELECT count(*) FROM audit_entries") != before {
		t.Fatal("unexpected delivery or audit entry")
	}
}
