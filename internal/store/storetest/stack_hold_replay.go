package storetest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/stack"
)

// CheckHeldStackReplay compares the same authorized release across transactions.
// Journal appends do not change the writer revision.
func CheckHeldStackReplay(
	t *testing.T,
	seed func(string, ...any),
	read func(in *changehold.Release) (*changehold.StackReplay, error),
) {
	t.Helper()
	in := seedHeldJournal(t, seed)
	snapshot := func() *changehold.StackReplay {
		t.Helper()
		got, err := read(in)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	empty := snapshot()
	if empty.Base != nil || empty.Check(snapshot()) != nil {
		t.Fatal("empty base changed without a write")
	}
	seedReplayCheckpoint(seed)
	fallback := snapshot()
	if fallback.Base == nil || fallback.Base.Update != "up-base" ||
		!errors.Is(empty.Check(fallback), changehold.ErrChanged) {
		t.Fatal("missing fallback checkpoint")
	}
	seed("UPDATE updates SET version = 2 WHERE id = 'up-1'")
	checkReplayChanges(t, seed, snapshot)
	seed("UPDATE updates SET journal_closed = true WHERE id = 'up-1'")
	if _, err := read(in); !errors.Is(err, stack.ErrUpdateConflict) {
		t.Fatalf("closed journal: %v", err)
	}
	seed("UPDATE updates SET journal_closed = false WHERE id = 'up-1'")
	seed("UPDATE update_journal SET blob_key = 'namespaces/ns-b/pulumi/stk-a/up-1/journal/1-attempta'")
	if _, err := read(in); !errors.Is(err, stack.ErrJournalKey) {
		t.Fatalf("cross-namespace batch: %v", err)
	}
}

func seedReplayCheckpoint(seed func(string, ...any)) {
	seed(`INSERT INTO updates(stack_id,id,kind,dry_run,status,version,revision,lease_digest,
lease_expires_at_ms,created_at_ms,started_at_ms,ended_at_ms)
VALUES ('stk-a','up-base','update',false,'succeeded',1,3,$1,0,1,2,7)`, stackLeaseDigest())
	seed(
		`INSERT INTO checkpoints(stack_id,update_id,lease_digest,schema_version,sequence,digest,invalid,features,saved_at_ms,blob_key,size,blob_size)
VALUES ('stk-a','up-base',$1,3,0,$2,false,'[]',7,'namespaces/ns-a/pulumi/stk-a/up-base/0-attempta',10,12)`,
		stackLeaseDigest(),
		stackLeaseDigest(),
	)
}

func checkReplayChanges(t *testing.T, seed func(string, ...any), snapshot func() *changehold.StackReplay) {
	t.Helper()
	before := snapshot()
	if before.Base == nil || before.Check(snapshot()) != nil {
		t.Fatal("previous version was not stable")
	}
	changes := []string{
		"UPDATE updates SET revision = revision + 1 WHERE id = 'up-1'",
		"UPDATE checkpoints SET blob_key = 'namespaces/ns-a/pulumi/stk-a/up-base/0-attemptb'",
		"UPDATE checkpoints SET features = '[\"new\"]'",
		`INSERT INTO update_journal(stack_id,update_id,arrival,blob_key,sha256,md5,size,lowest_sequence,sequence_ids,operation_ids)
SELECT stack_id,update_id,2,'namespaces/ns-a/pulumi/stk-a/up-1/journal/2-attemptb',sha256,md5,size,2,'[2]','[]' FROM update_journal WHERE arrival = 1`,
		"UPDATE update_journal SET arrival = 3 WHERE arrival = 1",
		"UPDATE update_journal SET size = size + 1 WHERE arrival = 2",
	}
	for _, stmt := range changes {
		seed(stmt)
		after := snapshot()
		if err := before.Check(after); !errors.Is(err, changehold.ErrChanged) {
			t.Fatalf("replay after %s: %v", stmt, err)
		}
		before = after
	}
	seed("UPDATE update_journal SET sha256 = $1 WHERE arrival = 2", make([]byte, digestBytes))
	if err := before.Check(snapshot()); !errors.Is(err, changehold.ErrChanged) {
		t.Fatalf("same key with changed digest: %v", err)
	}
}

func seedHeldJournal(t *testing.T, seed func(string, ...any)) *changehold.Release {
	t.Helper()
	in := SeedIdleStack(t, seed)
	seed(`UPDATE updates SET status = 'running', version = 3, ended_at_ms = 0, journal_version = 1
WHERE id = 'up-1'`)
	seed(
		`INSERT INTO update_journal (stack_id,update_id,arrival,blob_key,sha256,md5,size,lowest_sequence,sequence_ids,operation_ids)
VALUES ('stk-a','up-1',1,'namespaces/ns-a/pulumi/stk-a/up-1/journal/1-attempta',$1,$2,1,1,'[1]','[]')`,
		stackLeaseDigest(),
		stackLeaseDigest(),
	)
	return in
}
