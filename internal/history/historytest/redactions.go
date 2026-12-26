package historytest

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// RedactionPorts is history.RedactionLog and historyshredsvc.Log under test, with
// the namespaces for the fence.
type RedactionPorts interface {
	namespace.Store
	history.RedactionLog
	historyshredsvc.Log
}

// RedactionStore is every persistence port that RunRedactions exercises:
// RedactionPorts, and the audit entries that a try appends.
type RedactionStore interface {
	RedactionPorts

	// AuditEntries returns every audit entry of the namespace ns in the order
	// of the sequence.
	AuditEntries(ctx context.Context, ns namespace.Name) ([]audit.Entry, error)
}

// RedactionFactory returns a fresh, empty store for one subtest.
type RedactionFactory func(t *testing.T) RedactionStore

// redactionCase is one case of RunRedactions.
type redactionCase struct {
	test func(t *testing.T, s RedactionStore)
	name string
}

// RunRedactions runs the conformance suite for history.RedactionLog and
// historyshredsvc.Log.
func RunRedactions(t *testing.T, newStore RedactionFactory) {
	t.Helper()

	cases := []redactionCase{
		{name: "append then get by ID and by item", test: testAppendGet},
		{name: "append makes a pending live target first, then each backup target", test: testAppendTargets},
		{name: "a second redaction of one item is ErrRedacted", test: testAppendTwice},
		{name: "an invalid record is refused", test: testAppendInvalid},
		{name: "get of a missing record is ErrRedactionNotFound", test: testGetMissing},
		{name: "list answers the records of one unit newest first", test: testListNewestFirst},
		{name: "pending shreds stay listed until every target is done", test: testPendingUntilDone},
		{name: "finish of a done target keeps the first time", test: testFinishTwice},
		{name: "an unknown target is ErrTargetNotFound", test: testUnknownTarget},
		{name: "a stale fence refuses every write", test: testRedactionFenced},
		{name: "a requeue sets only the named targets pending again", test: testRequeueShreds},
		{name: "a requeue changes only the namespace of its fence", test: testRequeueScoped},
		{name: "a requeue refuses an empty name and a stale fence", test: testRequeueRefused},
	}

	for _, tc := range append(cases, shredCases()...) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.test(t, newStore(t))
		})
	}
}

// stateItem returns the reference of a state item of the unit unitID in
// the namespace "acme".
func stateItem(unitID, item string) history.ItemRef {
	return history.ItemRef{Unit: unitOf(unitID), Kind: secret.ItemKindState, Item: item}
}

// mustAppend appends r with targets and returns the stored record.
func mustAppend(
	t *testing.T, s RedactionPorts, r history.Redaction, targets []string, fence namespace.Fence,
) history.Redaction {
	t.Helper()

	got, err := s.AppendRedaction(t.Context(), r, targets, fence)
	if err != nil {
		t.Fatalf("append redaction %s: %v", r.ID, err)
	}

	return got
}

func testAppendGet(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	r := newRedaction(stateItem("ws-one", "sv-1"), suiteTime())
	mustAppend(t, s, r, nil, fence)

	byID, err := s.GetRedaction(t.Context(), "acme", r.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	if byID.ID != r.ID || byID.Reason != r.Reason || byID.Item != r.Item || byID.ItemKey != r.ItemKey ||
		!byID.At.Equal(r.At) || byID.By != r.By || byID.Cause != r.Cause {
		t.Errorf("get = %+v, want %+v", byID, r)
	}

	byItem, err := s.RedactionOf(t.Context(), r.Item)
	if err != nil || byItem.ID != r.ID {
		t.Errorf("redaction of item = %s, %v, want %s", byItem.ID, err, r.ID)
	}

	_, err = s.RedactionOf(
		t.Context(),
		stateItem("ws-one", "sv-2"),
	)
	if !errors.Is(
		err,
		history.ErrRedactionNotFound,
	) {
		t.Errorf("redaction of another item err = %v, want ErrRedactionNotFound", err)
	}
}

func testAppendTargets(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	r := newRedaction(stateItem("ws-one", "sv-1"), suiteTime())

	got := mustAppend(t, s, r, []string{backupTarget, "s3://bucket/prefix"}, fence)

	names := make([]string, 0, len(got.Targets))

	for i := range got.Targets {
		target := &got.Targets[i]
		names = append(names, target.Target)

		if target.State != history.ShredPending || target.Attempts != 0 {
			t.Errorf("target %s = %+v, want pending with no try", target.Target, target)
		}
	}

	if want := []string{history.LiveTarget, backupTarget, "s3://bucket/prefix"}; !slices.Equal(names, want) {
		t.Errorf("targets = %v, want %v", names, want)
	}

	if !got.Pending() {
		t.Error("a new redaction is not pending")
	}
}

func testAppendTwice(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	item := stateItem("ws-one", "sv-1")
	first := mustAppend(t, s, newRedaction(item, suiteTime()), nil, fence)

	got, err := s.AppendRedaction(t.Context(), newRedaction(item, suiteTime().Add(time.Minute)), nil, fence)
	if !errors.Is(err, history.ErrRedacted) {
		t.Fatalf("second redaction err = %v, want ErrRedacted", err)
	}

	if got.ID != first.ID {
		t.Errorf("second redaction answers %s, want the first %s", got.ID, first.ID)
	}
}

func testAppendInvalid(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)

	cases := []struct {
		edit func(r *history.Redaction)
		want error
		name string
	}{
		{name: "empty reason", edit: func(r *history.Redaction) { r.Reason = " " }, want: history.ErrInvalidReason},
		{
			name: "unknown cause",
			edit: func(r *history.Redaction) { r.Cause = "other" },
			want: history.ErrInvalidRedaction,
		},
		{name: "no actor", edit: func(r *history.Redaction) { r.By.Subject = "" }, want: history.ErrInvalidRedaction},
		{name: "bad item", edit: func(r *history.Redaction) { r.Item.Item = "" }, want: history.ErrInvalidItem},
	}

	for _, tc := range cases {
		r := newRedaction(stateItem("ws-one", "sv-1"), suiteTime())
		tc.edit(&r)

		if _, err := s.AppendRedaction(t.Context(), r, nil, fence); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func testGetMissing(t *testing.T, s RedactionStore) {
	t.Helper()
	makeNamespace(t, s)

	_, err := s.GetRedaction(
		t.Context(),
		"acme",
		history.NewRedactionID(),
	)
	if !errors.Is(
		err,
		history.ErrRedactionNotFound,
	) {
		t.Errorf("get missing err = %v, want ErrRedactionNotFound", err)
	}
}

func testListNewestFirst(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)

	var want []history.RedactionID

	for i := range 3 {
		r := newRedaction(
			stateItem("ws-one", []string{"sv-1", "sv-2", "sv-3"}[i]),
			suiteTime().Add(time.Duration(i)*time.Minute),
		)
		mustAppend(t, s, r, nil, fence)
		want = append([]history.RedactionID{r.ID}, want...)
	}

	mustAppend(t, s, newRedaction(stateItem("ws-two", "sv-1"), suiteTime()), nil, fence)

	first, err := s.ListRedactions(t.Context(), unitOf("ws-one"), nil, 2)
	if err != nil || len(first) != 2 {
		t.Fatalf("first page = %d records, %v, want 2", len(first), err)
	}

	last := first[len(first)-1]

	rest, err := s.ListRedactions(
		t.Context(),
		unitOf("ws-one"),
		&history.RedactionCursor{At: last.At, ID: last.ID},
		2,
	)
	if err != nil {
		t.Fatalf("second page: %v", err)
	}

	items := slices.Concat(first, rest)
	got := make([]history.RedactionID, 0, len(items))
	for i := range items {
		r := items[i]
		got = append(got, r.ID)
	}

	if !slices.Equal(got, want) {
		t.Errorf("listed = %v, want %v", got, want)
	}
}

func testPendingUntilDone(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	r := mustAppend(t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), []string{backupTarget}, fence)

	for _, target := range []string{history.LiveTarget, backupTarget} {
		want := []historyshredsvc.Due{{ID: r.ID, Namespace: "acme"}}
		if got := dueShreds(t, s, target, suiteTime()); !slices.Equal(got, want) {
			t.Fatalf("due for %s = %v, want %v", target, got, want)
		}

		shredsOf(s, r, fence).finish(t, target, suiteTime().Add(time.Hour))

		if got := dueShreds(t, s, target, suiteTime().Add(48*time.Hour)); len(got) != 0 {
			t.Errorf("due for %s after its end = %v, want none", target, got)
		}
	}

	if got := redactionOf(t, s, r); got.Pending() {
		t.Errorf("redaction after every target = %+v, want done", got)
	}
}

func testFinishTwice(t *testing.T, s RedactionStore) {
	t.Helper()
	r, fence := oneRedaction(t, s)
	try := shredsOf(s, r, fence).start(t, suiteTime())
	first := suiteTime().Add(time.Hour)

	for _, at := range []time.Time{first, first.Add(time.Hour)} {
		f := historyshredsvc.Finish{At: at, ID: r.ID, Target: history.LiveTarget, TryID: try.ID}
		if err := s.FinishShred(t.Context(), f, ShredEntry(r), fence); err != nil {
			t.Fatalf("finish at %v: %v", at, err)
		}
	}

	if got := liveOf(t, s, r); !got.DoneAt.Equal(first) {
		t.Errorf("done at = %v, want the first time %v", got.DoneAt, first)
	}

	if n := len(auditEntries(t, s)); n != 2 {
		t.Errorf("audit entries after a start and two finishes = %d, want 2", n)
	}
}

func testUnknownTarget(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	r := mustAppend(t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), nil, fence)

	for name, err := range shredWrites(t, s, r, "dir:/other", fence) {
		if !errors.Is(err, history.ErrTargetNotFound) {
			t.Errorf("%s of an unknown target err = %v, want ErrTargetNotFound", name, err)
		}
	}

	unknown := r
	unknown.ID = history.NewRedactionID()

	for name, err := range shredWrites(t, s, unknown, history.LiveTarget, fence) {
		if !errors.Is(err, history.ErrRedactionNotFound) {
			t.Errorf("%s of an unknown redaction err = %v, want ErrRedactionNotFound", name, err)
		}
	}
}

func testRedactionFenced(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	stale := staleFence(fence)
	r := newRedaction(stateItem("ws-one", "sv-1"), suiteTime())

	if _, err := s.AppendRedaction(t.Context(), r, nil, stale); !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("append with a stale fence err = %v, want ErrFenced", err)
	}

	if _, err := s.RedactionOf(t.Context(), r.Item); !errors.Is(err, history.ErrRedactionNotFound) {
		t.Errorf("a fenced append left a record: err = %v", err)
	}

	r = mustAppend(t, s, r, nil, fence)

	for name, err := range shredWrites(t, s, r, history.LiveTarget, stale) {
		if !errors.Is(err, namespace.ErrFenced) {
			t.Errorf("%s with a stale fence err = %v, want ErrFenced", name, err)
		}
	}

	if got := redactionOf(t, s, r).Targets[0]; got != r.Targets[0] || len(auditEntries(t, s)) != 0 {
		t.Errorf("target after fenced writes = %+v, want no change and no entry", got)
	}
}

// testRequeueShreds checks the restore rule: after the swap, only the live
// target and the source target of the restore become pending again.
func testRequeueShreds(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	const other = "s3://bucket/prefix"
	r := mustAppend(
		t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), []string{backupTarget, other}, fence,
	)

	failed := newFailure(r, backupTarget, suiteTime(), historyshredsvc.Unreachable)
	if err := s.NoteShredFailure(t.Context(), failed, ShredEntry(r), fence); err != nil {
		t.Fatalf("note failure: %v", err)
	}

	for _, target := range []string{history.LiveTarget, backupTarget, other} {
		shredsOf(s, r, fence).finish(t, target, suiteTime().Add(time.Hour))
	}

	requeueErr := s.RequeueShreds(t.Context(), []string{history.LiveTarget, backupTarget}, fence)
	if requeueErr != nil {
		t.Fatalf("requeue: %v", requeueErr)
	}

	got, err := s.GetRedaction(t.Context(), "acme", r.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	want := map[string]history.ShredState{
		history.LiveTarget: history.ShredPending,
		backupTarget:       history.ShredPending,
		other:              history.ShredDone,
	}

	for i := range got.Targets {
		target := &got.Targets[i]
		if target.State != want[target.Target] {
			t.Errorf("target %s after a requeue = %s, want %s", target.Target, target.State, want[target.Target])
		}
	}

	if got.Targets[1].Attempts != 2 {
		t.Errorf("tries of %s after a requeue = %d, want 2", backupTarget, got.Targets[1].Attempts)
	}

	if due := dueShreds(t, s, history.LiveTarget, suiteTime()); len(due) != 1 {
		t.Errorf("due after a requeue = %v, want 1", due)
	}
}

// finishAllTargets marks each target of r done.
func finishAllTargets(t *testing.T, s RedactionStore, r history.Redaction, fence namespace.Fence) {
	t.Helper()

	for i := range r.Targets {
		target := &r.Targets[i]
		shredsOf(s, r, fence).finish(t, target.Target, suiteTime().Add(time.Hour))
	}
}

// testRequeueScoped checks that a requeue under the fence of one namespace
// leaves the targets of every other namespace as they are.
func testRequeueScoped(t *testing.T, s RedactionStore) {
	t.Helper()
	fenceA := makeNamespace(t, s)
	fenceB := makeNamedNamespace(t, s, "beta")

	unitB := history.Unit{Namespace: "beta", Tool: "opentofu", ID: "ws-b"}
	itemB := history.ItemRef{Unit: unitB, Kind: secret.ItemKindState, Item: "sv-1"}

	a := mustAppend(t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), []string{backupTarget}, fenceA)
	b := mustAppend(t, s, newRedaction(itemB, suiteTime()), []string{backupTarget}, fenceB)

	finishAllTargets(t, s, a, fenceA)
	finishAllTargets(t, s, b, fenceB)

	if err := s.RequeueShreds(t.Context(), []string{history.LiveTarget, backupTarget}, fenceA); err != nil {
		t.Fatalf("requeue in acme: %v", err)
	}

	gotA, err := s.GetRedaction(t.Context(), "acme", a.ID)
	if err != nil {
		t.Fatalf("get acme record: %v", err)
	}

	for i := range gotA.Targets {
		target := &gotA.Targets[i]
		if target.State != history.ShredPending {
			t.Errorf("acme target %s = %s, want pending", target.Target, target.State)
		}
	}

	gotB, err := s.GetRedaction(t.Context(), "beta", b.ID)
	if err != nil {
		t.Fatalf("get beta record: %v", err)
	}

	for i := range gotB.Targets {
		target := &gotB.Targets[i]
		if target.State != history.ShredDone {
			t.Errorf("beta target %s after a requeue in acme = %s, want done", target.Target, target.State)
		}
	}
}

// testRequeueRefused checks that a requeue refuses an empty target name and
// a stale fence, and changes nothing.
func testRequeueRefused(t *testing.T, s RedactionStore) {
	t.Helper()
	fence := makeNamespace(t, s)
	r := mustAppend(t, s, newRedaction(stateItem("ws-one", "sv-1"), suiteTime()), []string{backupTarget}, fence)
	finishAllTargets(t, s, r, fence)

	err := s.RequeueShreds(t.Context(), []string{backupTarget, ""}, fence)
	if !errors.Is(err, history.ErrInvalidRedaction) {
		t.Errorf("requeue of an empty name err = %v, want ErrInvalidRedaction", err)
	}

	err = s.RequeueShreds(t.Context(), []string{backupTarget}, staleFence(fence))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Errorf("requeue with a stale fence err = %v, want ErrFenced", err)
	}

	got, err := s.GetRedaction(t.Context(), "acme", r.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}

	for i := range got.Targets {
		target := &got.Targets[i]
		if target.State != history.ShredDone {
			t.Errorf("target %s after a refused requeue = %s, want done", target.Target, target.State)
		}
	}
}
