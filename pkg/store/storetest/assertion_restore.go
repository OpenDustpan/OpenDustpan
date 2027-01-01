package storetest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/samlreplay"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/session"
)

// testRestoreKeepsUsedAssertions proves that a restore keeps the records of the
// SAML assertions that the live installation used, and brings back none from the
// backup. Assertion A is used before the backup and assertion B after it, both on
// the live store. A restore that dropped either record would let an assertion that
// a server used work again. An assertion that only the store of the backup used
// is not a live record, so the restore does not bring it in.
func testRestoreKeepsUsedAssertions(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	src := newStore(t)
	dst := newStore(t)

	srcAssertions, srcOK := any(src).(samlreplay.Store)
	dstAssertions, dstOK := any(dst).(samlreplay.Store)

	if !srcOK || !dstOK {
		t.Skip("the store keeps no records of used assertions")
	}

	ps := portableRestoreStores(t, src, dst)
	ctx := t.Context()

	now := time.UnixMilli(1_800_000_000_000)
	until := now.Add(samlreplay.MaxLife)
	use := func(s samlreplay.Store, assertion string) error {
		return s.UseAssertion(ctx, "corp", samlreplay.DigestOf(assertion), now, until)
	}

	if err := use(srcAssertions, "_only-in-backup-store"); err != nil {
		t.Fatalf("use of the assertion of the backup store: %v", err)
	}

	if err := use(dstAssertions, "_before-backup"); err != nil {
		t.Fatalf("use of assertion A: %v", err)
	}

	seedBackupStore(t, ps.src)
	sink, sum, files := exportPortable(t, ps.src)

	if err := use(dstAssertions, "_after-backup"); err != nil {
		t.Fatalf("use of assertion B: %v", err)
	}

	if _, err := ps.dst.StagePortable(ctx, sink.read, backup.WantOf(sum), files, StageAs(t, ps.dst)); err != nil {
		t.Fatalf("stage portable backup: %v", err)
	}

	if err := ps.dst.ApplyStaging(ctx); err != nil {
		t.Fatalf("apply staged backup: %v", err)
	}

	for _, assertion := range []string{"_before-backup", "_after-backup"} {
		if err := use(dstAssertions, assertion); !errors.Is(err, session.ErrReplay) {
			t.Errorf("use of %s after the restore = %v, want ErrReplay", assertion, err)
		}
	}

	if err := use(dstAssertions, "_only-in-backup-store"); err != nil {
		t.Errorf(
			"use of the assertion of the backup store after the restore = %v, want nil: a backup holds no assertion records",
			err,
		)
	}
}
