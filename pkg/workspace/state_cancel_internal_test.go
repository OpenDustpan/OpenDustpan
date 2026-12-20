package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ctxread"
	"opendustpan.org/opendustpan/pkg/blob"
)

// countCtx is a context that counts the calls of Err. It answers
// context.Canceled from call cancelAt on, and never ends when cancelAt is
// zero. The number of calls is the work that a read did: the decode checks
// the context once for each chunk that it reads, and the list once for each
// resource that it walks. Only one goroutine may use it.
type countCtx struct {
	calls    int
	cancelAt int
}

func (*countCtx) Deadline() (time.Time, bool) { return time.Time{}, false }

func (*countCtx) Done() <-chan struct{} { return nil }

func (*countCtx) Value(any) any { return nil }

func (c *countCtx) Err() error {
	c.calls++
	if c.cancelAt > 0 && c.calls >= c.cancelAt {
		return context.Canceled
	}

	return nil
}

// cancelState returns a state with n resources, each with one instance that
// holds a plain attribute of pad bytes.
func cancelState(n, pad int) []byte {
	var b strings.Builder

	b.WriteString(`{"version":4,"serial":1,"lineage":"l","outputs":{},"resources":[`)

	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}

		fmt.Fprintf(&b, `{"mode":"managed","type":"t","name":"r%d","provider":"p",`+
			`"instances":[{"attributes":{"v":%q}}]}`, i, strings.Repeat("x", pad))
	}

	b.WriteString(`]}`)

	return []byte(b.String())
}

// boundedDecodeChecks returns the number of context checks of one bounded
// decode of state that is not canceled.
func boundedDecodeChecks(t *testing.T, state []byte) int {
	t.Helper()

	ctx := &countCtx{calls: 0, cancelAt: 0}

	if _, err := decodeBoundedState(ctx, state); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return ctx.calls
}

// readChecks returns the number of context checks that a bare decoder makes
// when it reads state through the reader of the decode: one for each Read.
func readChecks(t *testing.T, state []byte) int {
	t.Helper()

	ctx := &countCtx{calls: 0, cancelAt: 0}

	dec := json.NewDecoder(ctxread.NewReader(ctx, bytes.NewReader(state)))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return ctx.calls
}

// TestDecodeBoundedStateChecksTheContext proves that the decode checks the
// context once for each chunk that it reads and once after the decode, and
// that it stops at the first check that finds the context ended.
func TestDecodeBoundedStateChecksTheContext(t *testing.T) {
	t.Parallel()

	state := cancelState(2000, 500)

	total := boundedDecodeChecks(t, state)
	if reads := readChecks(t, state); total != reads+1 {
		t.Fatalf("the decode checked the context %d times, want %d: one for each of %d reads and one after the decode",
			total, reads+1, reads)
	}

	if minimum := len(state)/ctxread.ChunkSize + 1; total < minimum {
		t.Fatalf(
			"a decode of %d bytes checked the context %d times, want at least %d: one for each chunk and one after",
			len(state),
			total,
			minimum,
		)
	}

	for _, k := range []int{1, total / 2, total - 1, total} {
		ctx := &countCtx{calls: 0, cancelAt: k}

		_, err := decodeBoundedState(ctx, state)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel at check %d of %d: err = %v, want context.Canceled", k, total, err)
		}

		if ctx.calls != k {
			t.Fatalf(
				"cancel at check %d of %d: the decode checked %d times, want it to stop at %d",
				k,
				total,
				ctx.calls,
				k,
			)
		}
	}
}

// TestDecodeStateStopsOnACanceledRequest proves that the decode without the
// depth bound, which the rollback change uses, also reads through the
// reader that checks the context.
func TestDecodeStateStopsOnACanceledRequest(t *testing.T) {
	t.Parallel()

	ctx := &countCtx{calls: 0, cancelAt: 1}

	_, err := decodeState(ctx, cancelState(10, 10))
	if !errors.Is(err, context.Canceled) || ctx.calls != 1 {
		t.Fatalf("decode = %v after %d checks, want context.Canceled at the first check", err, ctx.calls)
	}
}

// TestListStateResourcesChecksEachStep proves that the list checks the context
// in the decode of both states and once for each resource of both loops, and
// that a cancel at any check stops the list with the error of the context. A
// canceled decode of the previous state is not a previous state that does not
// decode: the list stops and does not go on with no fingerprints.
func TestListStateResourcesChecksEachStep(t *testing.T) {
	t.Parallel()

	const resources = 150

	state := cancelState(resources, 40)
	perDecode := boundedDecodeChecks(t, state)

	full := &countCtx{calls: 0, cancelAt: 0}
	if _, err := ListStateResources(full, state, state, StateListQuery{Cursor: "", Size: 10, Filter: ""}); err != nil {
		t.Fatalf("list: %v", err)
	}

	if want := 2*perDecode + 2*resources; full.calls != want {
		t.Fatalf(
			"the list checked the context %d times, want %d: two decodes of %d checks and one check for each of %d resources in each of two loops",
			full.calls,
			want,
			perDecode,
			resources,
		)
	}

	for k := 1; k <= full.calls; k++ {
		ctx := &countCtx{calls: 0, cancelAt: k}

		_, err := ListStateResources(ctx, state, state, StateListQuery{Cursor: "", Size: 10, Filter: ""})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel at check %d of %d: err = %v, want context.Canceled", k, full.calls, err)
		}

		if ctx.calls != k {
			t.Fatalf(
				"cancel at check %d of %d: the list checked %d times, want it to stop at %d",
				k,
				full.calls,
				ctx.calls,
				k,
			)
		}
	}
}

// TestListStateResourcesNearTheSizeCapStopsInTheDecode proves that a canceled
// list of a state near the state size cap stops in the decode: at the third
// check, after it read at most two chunks of the state.
func TestListStateResourcesNearTheSizeCapStopsInTheDecode(t *testing.T) {
	t.Parallel()

	const pad = 4000

	state := cancelState(DefaultMaxStateBytes*95/100/(pad+120), pad)
	if len(state) < DefaultMaxStateBytes*9/10 || len(state) > DefaultMaxStateBytes {
		t.Fatalf("the test state has %d bytes, want near the cap of %d", len(state), DefaultMaxStateBytes)
	}

	ctx := &countCtx{calls: 0, cancelAt: 3}

	_, err := ListStateResources(ctx, state, nil, StateListQuery{Cursor: "", Size: 10, Filter: ""})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "decode state: read stopped") {
		t.Fatalf("err = %v, want context.Canceled from the read of the decode", err)
	}

	if ctx.calls != 3 {
		t.Fatalf("the list checked the context %d times, want 3: it read at most %d of %d bytes",
			ctx.calls, 2*ctxread.ChunkSize, len(state))
	}
}

// TestListStateResourcesStopsOnACanceledRequest proves that a list with a
// context that has ended returns the error of the context and no page.
func TestListStateResourcesStopsOnACanceledRequest(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	page, err := ListStateResources(ctx, cancelState(3, 1), nil, StateListQuery{Cursor: "", Size: 10, Filter: ""})
	if !errors.Is(err, context.Canceled) || len(page.Resources) != 0 {
		t.Fatalf("list = %d resources, %v, want none and context.Canceled", len(page.Resources), err)
	}
}

// TestRollbackChangeKeepsTheEndOfTheContext proves that a rollback change
// whose read stops because its context ended returns the error of the
// context, not ErrInvalidState: the state is not invalid.
func TestRollbackChangeKeepsTheEndOfTheContext(t *testing.T) {
	t.Parallel()

	state := cancelState(2, 1)
	ctx := &countCtx{calls: 0, cancelAt: 1}

	_, err := rollbackChangeOf(ctx, state, "sv-next", state, "sv-cur")
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalidState) {
		t.Fatalf("err = %v, want context.Canceled and not ErrInvalidState", err)
	}
}

// TestWriteChangeKeepsTheEndOfTheContext proves that the change of a write,
// whose decode stops because its context ended, returns the error of the
// context and not ErrInvalidState: the written state is not invalid. The
// decode of the current state stops the same way.
func TestWriteChangeKeepsTheEndOfTheContext(t *testing.T) {
	t.Parallel()

	state := cancelState(2, 1)

	for _, cancelAt := range []int{1, 4} {
		ctx := &countCtx{calls: 0, cancelAt: cancelAt}

		_, err := writeChangeOf(ctx, state, state, "sv-cur")
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalidState) {
			t.Fatalf("cancel at %d: err = %v, want context.Canceled and not ErrInvalidState", cancelAt, err)
		}
	}
}

// TestReadMergeUploadKeepsTheEndOfTheContext proves that the decode of a merge
// upload that stops because its context ended returns the error of the
// context, not a bad state: the upload is valid.
func TestReadMergeUploadKeepsTheEndOfTheContext(t *testing.T) {
	t.Parallel()

	data := cancelState(2, 1)

	var sv StateVersion

	sv.ID = "sv-merge"
	sv.MD5 = blob.DigestBytes(data).MD5

	s := new(Service)
	s.maxState = DefaultMaxStateBytes

	if _, _, err := s.readMergeUpload(t.Context(), sv, bytes.NewReader(data)); err != nil {
		t.Fatalf("read with a live context: %v", err)
	}

	ctx := &countCtx{calls: 0, cancelAt: 1}

	_, _, err := s.readMergeUpload(ctx, sv, bytes.NewReader(data))
	if !errors.Is(err, context.Canceled) || errors.Is(err, errBadState) {
		t.Fatalf("err = %v, want context.Canceled and not a bad state", err)
	}
}
