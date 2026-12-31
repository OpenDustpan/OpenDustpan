package backup_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/store/jobcheck"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// serviceOver builds one instance of the setup over target, which wraps
// the shared target with a fault.
func (d durableSetup) serviceOver(
	t *testing.T, exporter backup.PortableExporter, target blob.Store,
) *backup.Service {
	t.Helper()

	svc, err := backup.NewService(backup.Config{
		Jobs:        jobcheck.Checker{},
		Exporter:    exporter,
		Kinds:       fixedKind(installation.KindProduction),
		Registry:    d.reg,
		Operations:  d.reg.ops,
		Blobs:       d.source,
		StateOpener: nil,
		Target:      target,
		TargetName:  "mem:target",
		Now:         time.Now,
		Version:     "test-1.0",
		MaxSQLBytes: 0,
		Owner:       "guard",
		Lease:       0,
		Logger:      nil,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	return svc
}

// wideListStore is a target whose List also returns keys of other backups, as
// a target does that matches the prefix as a plain string prefix.
type wideListStore struct {
	*memStore

	extra []string
}

func (w *wideListStore) ListPage(ctx context.Context, req blob.PageRequest) (blob.Page, error) {
	page, err := w.memStore.ListPage(ctx, req)
	if err != nil {
		return blob.Page{}, err
	}

	for _, name := range w.extra {
		key, parseErr := blob.ParseKey(name)
		if parseErr != nil {
			return blob.Page{}, parseErr
		}

		page.Objects = append(page.Objects, blob.Object{ModifiedAt: time.Time{}, Key: key})
	}

	return page, nil
}

func TestClearPartialRefusesAKeyOfAnotherBackup(t *testing.T) {
	t.Parallel()

	setup := newDurableSetup()
	foreign := "backups/bkp-guard0/manifest.json"
	setup.target.storeObject(t, foreign, []byte("{}"))

	target := &wideListStore{memStore: setup.target, extra: []string{foreign}}
	svc := setup.serviceOver(t, &stubExporter{sum: testSummary(), data: tableData, err: nil}, target)

	_, err := svc.Run(t.Context(), backup.ID("bkp-guard"))
	if !errors.Is(err, backup.ErrFailed) || !strings.Contains(err.Error(), "refuse to delete") {
		t.Fatalf("run = %v, want ErrFailed with the refusal", err)
	}

	if !setup.target.has(foreign) {
		t.Fatalf("the object %q of another backup was deleted", foreign)
	}
}

func TestRunFailsAnOperationThatEndedWithoutAWorker(t *testing.T) {
	t.Parallel()

	setup := newDurableSetup()
	svc := setup.serviceOver(t, &panicExporter{calls: atomic.Int64{}}, setup.target)

	ctx, cancel := context.WithTimeout(t.Context(), durableWait)
	defer cancel()

	_, err := svc.Run(ctx, backup.ID("bkp-run-panics"))
	if !errors.Is(err, backup.ErrFailed) {
		t.Fatalf("run = %v, want ErrFailed", err)
	}
}

// dropAfterManifest deletes dropKey as soon as the manifest lands, as the
// late delete of a holder that lost its claim does after the write step.
type dropAfterManifest struct {
	*memStore

	dropKey string
}

func (d *dropAfterManifest) Put(ctx context.Context, key blob.Key, r io.Reader) error {
	if err := d.memStore.Put(ctx, key, r); err != nil {
		return err
	}

	if strings.HasSuffix(key.String(), "/manifest.json") {
		dropKey, err := blob.ParseKey(d.dropKey)
		if err != nil {
			return err
		}

		return d.Delete(ctx, dropKey)
	}

	return nil
}

func TestFinishFailsABackupThatLostAFile(t *testing.T) {
	t.Parallel()

	setup := newDurableSetup()
	id := backup.ID("bkp-lost-file")
	dropped := attemptDir(id) + backup.PortablePath(backup.Tables[0])
	target := &dropAfterManifest{memStore: setup.target, dropKey: dropped}
	svc := setup.serviceOver(t, &stubExporter{sum: testSummary(), data: tableData, err: nil}, target)

	_, err := svc.Run(t.Context(), id)
	if !errors.Is(err, backup.ErrFailed) || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("run = %v, want ErrFailed with the missing object", err)
	}

	row, getErr := setup.reg.GetBackup(t.Context(), id)
	if getErr != nil || row.State != backup.StateFailed {
		t.Fatalf("row = %+v, %v, want failed", row, getErr)
	}
}

// Each frozen worker leaves a partial table write and cannot renew its claim.
func TestHaKillBackupSurvivorCrash(t *testing.T) {
	t.Parallel()
	synctest.Test(t, checkSurvivorCrash)
}

func waitForExport(t *testing.T, gate *gateExporter, owner string, lease time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), lease+durableWait)
	defer cancel()
	select {
	case <-gate.entered:
	case <-ctx.Done():
		t.Fatalf("%s never reached export", owner)
	}
}

func checkSurvivorCrash(t *testing.T) {
	t.Helper()
	const lease = 30 * time.Second
	setup := newDurableSetup()
	id := backup.ID("bkp-reclaim")
	stale := make([]*gateExporter, 0, 2)
	for i, owner := range []string{"holder", "survivor"} {
		gate := newGateExporter(t)
		stale = append(stale, gate)
		store := &frozenStore{Store: setup.reg.ops, frozen: atomic.Bool{}}
		svc := setup.service(t, gate, store, lease, owner)
		startWorker(t, svc)
		if i == 0 {
			if err := svc.Start(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}
		waitForExport(t, gate, owner, lease)
		store.frozen.Store(true)
	}
	gate := newGateExporter(t)
	gate.idle = true
	svc := setup.service(t, gate, setup.reg.ops, lease, "third")
	startWorker(t, svc)
	waitForExport(t, gate, "third", lease)
	close(gate.gate)
	waitRow(t, setup.reg, id, backup.StateSucceeded)
	for _, g := range stale {
		releaseStaleHolder(t, g)
	}
	op := waitOperation(
		t,
		setup.reg.ops,
		id,
		"third worker succeeded",
		func(o durable.Operation) bool { return o.State == durable.StateSucceeded },
	)
	if op.Attempt != 3 || op.Expiries != 2 {
		t.Fatalf("attempt %d expiries %d", op.Attempt, op.Expiries)
	}
	_, count, err := svc.Status(t.Context(), id)
	if err != nil || count != (durable.ExpiryCounts{Expiries: 2, Living: 0}) {
		t.Fatalf("expiry counts %+v, error %v", count, err)
	}
	assertCompleteBackup(t, setup.target, id)
}

// releaseStaleHolder opens the gate of a held export and waits until the
// holder made its late write and every worker of the bubble is blocked, so
// the checks after it see the result of that write.
func releaseStaleHolder(t *testing.T, gate *gateExporter) {
	t.Helper()
	close(gate.gate)
	select {
	case <-gate.resumed:
	case <-t.Context().Done():
		t.Fatal("test ended before the stale holder resumed")
	}
	synctest.Wait()
}

// A renewal stalls until the connection returns or the renewal deadline passes.
type renewalGap struct {
	durable.Store

	online chan struct{}
}

func (s *renewalGap) Extend(ctx context.Context, c durable.Claim, lease time.Duration) (durable.Claim, error) {
	select {
	case <-ctx.Done():
		return durable.Claim{}, namespace.ErrUnreachable
	case <-s.online:
		claim, err := s.Store.Extend(ctx, c, lease)
		if err != nil {
			return durable.Claim{}, fmt.Errorf("extend backup claim: %w", err)
		}
		return claim, nil
	}
}

// renewalGapCase is one database gap and the claim that must follow.
type renewalGapCase struct {
	gap time.Duration
	// owner is the holder of the claim after the gap.
	owner string
}

func TestBackupRenewalGap(t *testing.T) {
	t.Parallel()
	// The holder stops its work 10 seconds before its lease of 30 seconds
	// ends, so that it never works on a claim that another worker holds.
	cases := []renewalGapCase{
		{gap: 15 * time.Second, owner: "first"},
		{gap: 19 * time.Second, owner: "first"},
		{gap: 21 * time.Second, owner: "second"},
		{gap: 31 * time.Second, owner: "second"},
	}
	for _, tc := range cases {
		t.Run(tc.gap.String(), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				checkRenewalGap(t, tc)
			})
		})
	}
}

func checkRenewalGap(t *testing.T, tc renewalGapCase) {
	t.Helper()
	const lease = 30 * time.Second
	setup := newDurableSetup()
	id := backup.ID("bkp-gap")
	gate := newGateExporter(t)
	gate.idle = true
	store := &renewalGap{Store: setup.reg.ops, online: make(chan struct{})}
	first := setup.service(t, gate, store, lease, "first")
	startWorker(t, first)
	if err := first.Start(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	waitForExport(t, gate, "first", lease)
	// synctest advances the outage deadline only when every worker blocks.
	outage, endOutage := context.WithTimeout(t.Context(), tc.gap)
	defer endOutage()
	<-outage.Done()
	close(store.online)
	synctest.Wait()
	second := setup.service(
		t,
		&stubExporter{sum: testSummary(), data: tableData, err: nil},
		setup.reg.ops,
		lease,
		"second",
	)
	// Give the contender a full lease to take over under the virtual clock.
	window, endWindow := context.WithTimeout(t.Context(), lease)
	defer endWindow()
	startWorker(t, second)
	<-window.Done()
	op, ok := findOperation(t, setup.reg.ops, id)
	releaseStaleHolder(t, gate)
	if !ok {
		t.Fatal("missing operation")
	}
	if tc.owner == "first" {
		if op.State != durable.StateRunning || op.Attempt != 1 || op.Claim.Owner != "first" {
			t.Fatalf("short gap lost claim: %+v", op)
		}
	} else if op.Attempt != 2 || op.State != durable.StateSucceeded {
		t.Fatalf("long gap did not transfer claim: %+v", op)
	}
	waitRow(t, setup.reg, id, backup.StateSucceeded)
	assertCompleteBackup(t, setup.target, id)
}
