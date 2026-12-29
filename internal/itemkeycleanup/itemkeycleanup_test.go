package itemkeycleanup_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/itemkeycleanup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
)

const (
	old   = 25 * time.Hour
	young = 23 * time.Hour
)

// TestCleanup deletes the old blob with no record in each namespace, and keeps a
// young one and one with a record. The entry has the fields of the cleanup, and a
// second run writes no entry.
func TestCleanup(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)
	r.store.seed(acme, young)
	named := r.store.seed(acme, old)
	r.store.seed(other, old)

	r.cfg.Records = recordsFunc(func(_ namespace.ID, blobs []secret.ItemKeyBlob) ([]secret.ItemKeyBlob, error) {
		ref, err := secret.ParseItemKeyBlobKey(named)
		if err != nil {
			return nil, errDown
		}

		return slices.DeleteFunc(slices.Clone(blobs), func(b secret.ItemKeyBlob) bool { return b == ref }), nil
	})

	want := itemkeycleanup.Result{
		Namespaces: 2,
		Deleted:    2,
		Denied:     0,
		NotHome:    0,
		Failed:     0,
		Held:       false,
		Capped:     false,
	}
	if got := r.run(t); got != want {
		t.Errorf("result = %+v, want %+v", got, want)
	}

	if a, o := r.store.count(acme), r.store.count(other); a != 2 || o != 0 {
		t.Errorf("blobs = %d and %d, want 2 and 0", a, o)
	}

	checkSuccessEntries(t, r.entries)
	r.run(t)

	if n := len(r.entries.entries); n != 2 {
		t.Errorf("a run that deletes nothing wrote %d entries", n-2)
	}
}

// checkSuccessEntries checks the entry of a run that deleted one blob in each of
// the two namespaces.
func checkSuccessEntries(t *testing.T, log *entryLog) {
	t.Helper()

	reason := "item key blobs with no record, older than 24h0m0s: 1 to delete"
	if got := log.reasons(); !slices.Equal(got, []string{reason, reason}) {
		t.Fatalf("entries = %q, want one for each namespace", got)
	}

	e := log.entries[0]
	if e.Subject != "housekeeping:item-key-cleanup" || e.PrincipalKind != audit.PrincipalKindService ||
		e.Action != "namespace:clean-up-item-keys" || e.Namespace != "acme" || e.ObjectID != string(acme) ||
		e.Outcome != audit.OutcomeSuccess || e.Kind != audit.KindChange || log.fences[0].FailoverVersion != 3 {
		t.Errorf("entry = %+v under %+v", e, log.fences[0])
	}
}

// TestCleanupDenied keeps the blobs of a namespace that refuses the principal, and
// when the authorizer fails. The denied entry names the cause and not the text of
// the error. The run goes on with the next namespace.
func TestCleanupDenied(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err    error
		reason string
	}{
		"no grant": {
			err:    identity.ErrDenied,
			reason: "denied: housekeeping:item-key-cleanup may not namespace:clean-up-item-keys",
		},
		"an IP allowlist": {
			err: fmt.Errorf("gate: %w", ipallow.ErrAddressNotAllowed),
			reason: "denied: the IP allowlist of the namespace refuses namespace:clean-up-item-keys: " +
				"the server has no client address for its own runs",
		},
		"an authorizer that fails": {
			err: errDown,
			reason: "denied: the server could not decide whether housekeeping:item-key-cleanup may " +
				"namespace:clean-up-item-keys",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.cfg.Authorizer = authorizer{Authorizer: nil, err: tc.err, denied: "acme"}
			r.store.seed(acme, old)
			r.store.seed(other, old)

			if res := r.run(t); res.Denied != 1 || res.Deleted != 1 || res.Failed != 0 {
				t.Errorf("result = %+v, want one denial and one delete", res)
			}

			if n := r.store.count(acme); n != 1 {
				t.Errorf("blobs of the namespace that denies = %d, want 1", n)
			}

			e := r.entries.entries[0]
			if e.Outcome != audit.OutcomeDenied || e.Namespace != "acme" || e.Reason != tc.reason {
				t.Errorf("denied entry = %+v, want the reason %q", e, tc.reason)
			}
		})
	}
}

// TestCleanupNotHome deletes nothing in a namespace whose primary installation is
// another one, or that was made again with another ID.
func TestCleanupNotHome(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)
	r.store.seed(other, old)

	r.cfg.Namespaces = testNamespaces(func(name namespace.Name) (namespace.Namespace, error) {
		if name == "acme" {
			return testNamespace(acme, name), namespace.ErrNotHome
		}

		return testNamespace("ns-cccccccccccccccccccc", name), nil
	})

	if res := r.run(t); res.NotHome != 1 || res.Failed != 1 || res.Deleted != 0 {
		t.Errorf("result = %+v, want one namespace of another installation and one failure", res)
	}

	if r.store.count(acme) != 1 || r.store.count(other) != 1 || len(r.entries.entries) != 0 {
		t.Errorf("a blob is gone or an entry is there: %q", r.entries.reasons())
	}

	// The check before the listing stops the run in the namespace. The check in
	// each batch would come after a lease.
	if n := r.leases.Takes(); n != 0 {
		t.Errorf("the run took %d leases, want 0", n)
	}
}

// TestCleanupDatabaseClock counts the age of a blob from the clock of the
// database, and deletes nothing when that clock does not answer or is far from
// the clock of the server.
func TestCleanupDatabaseClock(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		clock databaseClock
		age   time.Duration
		want  itemkeycleanup.Result
	}{
		"young for the database, old for the server": {
			clock: databaseClock{err: nil, now: testNow().Add(-2 * time.Minute)},
			age:   secret.ItemKeyBlobGracePeriod + time.Minute, want: cleanupResult(0, 0),
		},
		"old for both": {
			clock: databaseClock{err: nil, now: testNow().Add(-2 * time.Minute)},
			age:   secret.ItemKeyBlobGracePeriod + 3*time.Minute, want: cleanupResult(1, 0),
		},
		"far ahead": {clock: databaseClock{err: nil, now: testNow().Add(time.Hour)}, age: old, want: cleanupResult(0, 2)},
		"no answer": {clock: databaseClock{err: errDown, now: testNow()}, age: old, want: cleanupResult(0, 2)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.cfg.Clock = tc.clock
			r.store.seed(acme, tc.age)

			if res := r.run(t); res != tc.want {
				t.Errorf("result = %+v, want %+v", res, tc.want)
			}
		})
	}
}

// cleanupResult is the result of a run over the namespaces acme and other.
func cleanupResult(deleted, failed int) itemkeycleanup.Result {
	return itemkeycleanup.Result{
		Namespaces: 2, Deleted: deleted, Denied: 0, NotHome: 0, Failed: failed, Held: false, Capped: false,
	}
}

// TestCleanupMovesBetweenBatches stops when, after the first batch, another
// installation becomes the primary, the failover version changes, or the store
// refuses the fence.
func TestCleanupMovesBetweenBatches(t *testing.T) {
	t.Parallel()

	for name, move := range map[string]func(r *rig){
		"another primary installation": func(r *rig) {
			r.cfg.Namespaces = testNamespaces(func(name namespace.Name) (namespace.Namespace, error) {
				return testNamespace(acme, name), namespace.ErrNotHome
			})
		},
		"another failover version": func(r *rig) {
			r.cfg.Namespaces = testNamespaces(func(name namespace.Name) (namespace.Namespace, error) {
				ns := testNamespace(acme, name)
				ns.FailoverVersion++

				return ns, nil
			})
		},
		"a stale fence": func(r *rig) {
			r.entries.fail = func(audit.Entry) error { return namespace.ErrFenced }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMoveBetweenBatches(t, move)
		})
	}
}

// checkMoveBetweenBatches runs the cleanup over 150 orphans and calls move at the
// last delete of the first batch.
func checkMoveBetweenBatches(t *testing.T, move func(r *rig)) {
	t.Helper()

	r := newRig(t)
	for range 150 {
		r.store.seed(acme, old)
	}

	moved := newRig(t)
	move(moved)

	namespaces, deletes := r.cfg.Namespaces, 0

	r.cfg.Namespaces = testNamespaces(func(name namespace.Name) (namespace.Namespace, error) {
		if deletes >= 100 {
			return moved.cfg.Namespaces.WritableHere(t.Context(), name)
		}

		return namespaces.WritableHere(t.Context(), name)
	})
	r.store.onDelete = func(context.Context) error {
		deletes++
		if deletes == 100 {
			r.entries.fail = moved.entries.fail
		}

		return nil
	}

	if res := r.run(t); res.Deleted != 100 || r.store.count(acme) != 50 {
		t.Errorf("result = %+v, want a stop after 100 deletes", res)
	}
}

// TestCleanupStopsWithItsLease ends a slow batch with the context of the lease. A restore that waits for the lease then
// sees no more deletes.
func TestCleanupStopsWithItsLease(t *testing.T) {
	t.Parallel()

	// The third delete waits for the end of its context. With no end, the bubble
	// has nothing to wait for, and the test fails.
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		for range 10 {
			r.store.seed(acme, old)
		}

		deletes := 0
		r.store.onDelete = func(ctx context.Context) error {
			deletes++
			if deletes == 3 {
				<-ctx.Done()
			}

			return nil
		}

		if res := r.run(t); res.Deleted != 3 || res.Failed != 1 {
			t.Errorf("result = %+v, want a stop after 3 deletes", res)
		}

		got := r.entries.reasons()
		if len(got) != 2 || got[1] != "item key cleanup stopped: at least 3 of 10 deleted" {
			t.Errorf("entries = %q", got)
		}
	})
}

// TestCleanupHeld deletes nothing while a backup or a restore runs, and when the
// guard cannot tell. It stops the run and writes no entry.
func TestCleanupHeld(t *testing.T) {
	t.Parallel()

	for name, start := range map[string]func(r *rig){
		"a backup":           func(r *rig) { r.leases.Start(blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"}) },
		"a restore":          func(r *rig) { r.leases.Start(blobguard.Work{Kind: blobguard.Restore, ID: "rst-1"}) },
		"a guard that fails": func(r *rig) { r.leases.Fail(errDown) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRig(t)
			r.store.seed(acme, old)
			r.store.seed(other, old)
			start(r)

			waits := 0
			r.cfg.OnDeleteWait = func(blobguard.WaitReason) { waits++ }

			res := r.run(t)
			if !res.Held || res.Deleted != 0 || res.Namespaces != 1 || waits != 1 {
				t.Errorf("result = %+v with %d waits, want a held run that stops", res, waits)
			}

			if r.store.count(acme) != 1 || r.store.count(other) != 1 || len(r.entries.entries) != 0 {
				t.Errorf("a held run deleted a blob or wrote an entry: %q", r.entries.reasons())
			}
		})
	}
}

// TestCleanupHeldBetweenBatches stops when a backup starts after the first batch.
// The one entry is that of the first batch.
func TestCleanupHeldBetweenBatches(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	for range 150 {
		r.store.seed(acme, old)
	}

	deletes := 0
	r.store.onDelete = func(context.Context) error {
		deletes++
		if deletes == 100 {
			r.leases.Start(blobguard.Work{Kind: blobguard.Backup, ID: "bkp-1"})
		}

		return nil
	}

	if res := r.run(t); !res.Held || res.Deleted != 100 {
		t.Errorf("result = %+v, want a held run with 100 deletes", res)
	}

	if got := r.entries.reasons(); len(got) != 1 || !strings.HasSuffix(got[0], ": 100 to delete") {
		t.Errorf("entries = %q", got)
	}
}

// TestCleanupReadsNamesUnderLease keeps a blob that a restore named between the
// listing and the lease. The last entry says that nothing is deleted.
func TestCleanupReadsNamesUnderLease(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)

	r.cfg.Records = recordsFunc(func(_ namespace.ID, blobs []secret.ItemKeyBlob) ([]secret.ItemKeyBlob, error) {
		if r.leases.Takes() > 0 {
			return nil, nil
		}

		return blobs, nil
	})

	if res := r.run(t); res.Deleted != 0 || res.Failed != 0 || r.store.count(acme) != 1 {
		t.Errorf("result = %+v, want no delete", res)
	}

	if got := r.entries.reasons(); len(got) != 2 ||
		got[1] != "item key cleanup stopped: 0 of 1 deleted, the others have a record now" {
		t.Errorf("entries = %q", got)
	}
}

// TestCleanupEntryFails deletes nothing in a namespace whose audit entry fails,
// and goes on with the next one.
func TestCleanupEntryFails(t *testing.T) {
	t.Parallel()

	t.Run("the audit store is down", func(t *testing.T) {
		t.Parallel()
		checkEntryFails(t, errDown, "fenced=false")
	})

	t.Run("the fence is stale", func(t *testing.T) {
		t.Parallel()
		checkEntryFails(t, namespace.ErrFenced, "fenced=true")
	})
}

// checkEntryFails runs the cleanup with an audit store that answers entryErr for
// the entries of acme. The log must hold logged.
func checkEntryFails(t *testing.T, entryErr error, logged string) {
	t.Helper()

	r := newRig(t)
	r.store.seed(acme, old)
	r.store.seed(other, old)

	r.entries.fail = func(e audit.Entry) error {
		if e.Namespace == "acme" {
			return entryErr
		}

		return nil
	}

	if res := r.run(t); res.Failed != 1 || res.Deleted != 1 {
		t.Errorf("result = %+v, want one failure and one delete", res)
	}

	if r.store.count(acme) != 1 || r.store.count(other) != 0 {
		t.Error("a namespace with no entry lost its blob, or the next one kept it")
	}

	if live, err := r.leases.LiveLeases(t.Context()); err != nil || live != 0 {
		t.Errorf("live leases = %d, %v, want 0", live, err)
	}

	if !strings.Contains(r.logs.String(), logged) {
		t.Errorf("log = %s, want %s", r.logs, logged)
	}
}

// TestCleanupClockSkew deletes nothing when the clocks differ, and names the
// cause in the log.
func TestCleanupClockSkew(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)
	r.store.clock = testNow().Add(time.Hour)

	if res := r.run(t); res.Failed != 2 || res.Deleted != 0 || r.store.count(acme) == 0 {
		t.Errorf("result = %+v, want no delete", res)
	}

	if !strings.Contains(r.logs.String(), "clock_skew=true") {
		t.Errorf("log = %s, want the clock skew", r.logs)
	}
}

// TestCleanupHostileListing keeps an old object that no writer of item keys
// makes, and deletes nothing in a namespace whose records name a blob that nobody
// asked about.
func TestCleanupHostileListing(t *testing.T) {
	t.Parallel()

	t.Run("a key that no writer makes", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		hostile := blob.Key("namespaces/" + string(acme) + "/item-keys/hostile/v1-" + attempt)
		r.store.data[hostile], r.store.modified[hostile] = []byte("x"), testNow().Add(-old)
		r.store.seed(acme, old)

		if res := r.run(t); res.Failed != 0 || res.Deleted != 1 || r.store.count(acme) != 1 {
			t.Errorf("result = %+v, want only the item key blob deleted", res)
		}

		if _, ok := r.store.data[hostile]; !ok {
			t.Error("the cleanup deleted a key that is not an item key")
		}
	})

	t.Run("records of another blob", func(t *testing.T) {
		t.Parallel()

		r := newRig(t)
		r.store.seed(acme, old)
		r.cfg.Records = recordsFunc(func(namespace.ID, []secret.ItemKeyBlob) ([]secret.ItemKeyBlob, error) {
			return []secret.ItemKeyBlob{{
				Namespace: acme, ID: secret.NewItemKeyID(), Version: 1, Attempt: attempt,
			}}, nil
		})

		if res := r.run(t); res.Failed != 1 || res.Deleted != 0 || r.store.count(acme) != 1 {
			t.Errorf("result = %+v, want no delete", res)
		}
	})
}

// TestCleanupLimits deletes at most 1,000 blobs in one namespace, with one lease and
// one entry for each 100, and the next run deletes the rest.
func TestCleanupLimits(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	for range 1050 {
		r.store.seed(acme, old)
	}

	if res := r.run(t); !res.Capped || res.Deleted != 1000 || r.leases.Takes() != 10 || len(r.entries.entries) != 10 {
		t.Errorf("result = %+v with %d leases, want 1000 deletes and 10 leases", res, r.leases.Takes())
	}

	if res := r.run(t); res.Capped || res.Deleted != 50 {
		t.Errorf("second result = %+v, want 50 deletes", res)
	}
}

// TestCleanupGoesOn cleans the next namespace after a delete that fails, and the
// second entry has the number of deleted blobs.
func TestCleanupGoesOn(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)
	r.store.seed(acme, old)
	r.store.seed(other, old)

	deletes := 0
	r.store.onDelete = func(context.Context) error {
		deletes++
		if deletes == 2 {
			return errDown
		}

		return nil
	}

	if res := r.run(t); res.Failed != 1 || res.Deleted != 2 {
		t.Errorf("result = %+v, want one failure and two deletes", res)
	}

	if got := r.entries.reasons(); len(got) != 3 || got[1] != "item key cleanup stopped: at least 1 of 2 deleted" {
		t.Errorf("entries = %q", got)
	}
}

// TestCleanupEnds stops when its context ends, and still records the number of
// deleted blobs.
func TestCleanupEnds(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)
	r.store.seed(acme, old)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	r.store.onDelete = func(context.Context) error {
		cancel()

		return nil
	}

	res, err := r.cleaner(t).Run(ctx)
	if !errors.Is(err, context.Canceled) || res.Deleted != 1 || r.store.count(acme) != 1 {
		t.Errorf("run = %+v, %v, want one delete and the end of the context", res, err)
	}

	if got := r.entries.reasons(); len(got) != 2 || got[1] != "item key cleanup stopped: at least 1 of 2 deleted" {
		t.Errorf("entries = %q", got)
	}
}

// TestCleanupEntryAnswerLost writes a second entry when the store keeps the first
// one and still answers with an error, so the log does not claim a delete.
func TestCleanupEntryAnswerLost(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.store.seed(acme, old)

	r.entries.fail = func(e audit.Entry) error {
		if strings.HasSuffix(e.Reason, "1 to delete") {
			return errDown
		}

		return nil
	}

	if res := r.run(t); res.Failed != 1 || res.Deleted != 0 {
		t.Errorf("result = %+v, want one failure", res)
	}

	if got := r.entries.reasons(); !slices.Equal(got, []string{"item key cleanup stopped: 0 of 1 deleted"}) {
		t.Errorf("entries = %q", got)
	}
}

// TestCleanupCorrectionIsShort ends the entry that corrects a count on its own,
// and releases the lease before it. So a slow audit store holds back no
// shutdown and no restore.
func TestCleanupCorrectionIsShort(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.store.seed(acme, old)
		r.store.onDelete = func(context.Context) error { return errDown }

		ended := false

		r.entries.onEntry = func(ctx context.Context) {
			if len(r.entries.entries) == 0 {
				return
			}

			if live, err := r.leases.LiveLeases(ctx); err != nil || live != 0 {
				t.Errorf("live leases at the correction = %d, %v, want 0", live, err)
			}

			<-ctx.Done()

			ended = true
		}

		if res := r.run(t); res.Failed != 1 || !ended {
			t.Errorf("result = %+v, ended = %t, want an end of the entry", res, ended)
		}
	})
}

// TestCleanupListFails returns the error of the namespaces, so that the run
// counts as failed.
func TestCleanupListFails(t *testing.T) {
	t.Parallel()

	r := newRig(t)
	r.cfg.Namespaces = namespaceList{err: errDown, home: nil, list: nil}

	if _, err := r.cleaner(t).Run(t.Context()); !errors.Is(err, errDown) {
		t.Errorf("run = %v, want %v", err, errDown)
	}
}

// TestNewRefusesMissingDependency refuses each missing field and each principal
// that is not a service principal of its own.
func TestNewRefusesMissingDependency(t *testing.T) {
	t.Parallel()

	person := newRig(t).cfg.Principal
	person.Kind = identity.KindPerson

	server := newRig(t).cfg.Principal
	server.Subject = "@server"

	for name, change := range map[string]func(c *itemkeycleanup.Config){
		"blobs":            func(c *itemkeycleanup.Config) { c.Blobs = nil },
		"records":          func(c *itemkeycleanup.Config) { c.Records = nil },
		"namespaces":       func(c *itemkeycleanup.Config) { c.Namespaces = nil },
		"guard":            func(c *itemkeycleanup.Config) { c.Guard = nil },
		"entries":          func(c *itemkeycleanup.Config) { c.Entries = nil },
		"authorizer":       func(c *itemkeycleanup.Config) { c.Authorizer = nil },
		"logger":           func(c *itemkeycleanup.Config) { c.Logger = nil },
		"clock":            func(c *itemkeycleanup.Config) { c.Now = nil },
		"database clock":   func(c *itemkeycleanup.Config) { c.Clock = nil },
		"no principal":     func(c *itemkeycleanup.Config) { c.Principal = principal.Housekeeping(principal.HousekeepingPurpose{}) },
		"a person":         func(c *itemkeycleanup.Config) { c.Principal = person },
		"a server subject": func(c *itemkeycleanup.Config) { c.Principal = server },
	} {
		cfg := newRig(t).cfg
		change(&cfg)

		if _, err := itemkeycleanup.New(&cfg); !errors.Is(err, itemkeycleanup.ErrMissingDependency) {
			t.Errorf("%s: new = %v, want ErrMissingDependency", name, err)
		}
	}
}
