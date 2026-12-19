package stack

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

// cancelDeployment returns a deployment with n resources, each with a plain
// input of pad bytes.
func cancelDeployment(n, pad int) []byte {
	var b strings.Builder

	b.WriteString(`{"resources":[`)

	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}

		fmt.Fprintf(&b, `{"urn":"urn:pulumi:dev::web::t:m:T::r%d","type":"t:m:T","inputs":{"v":%q}}`,
			i, strings.Repeat("x", pad))
	}

	b.WriteString(`]}`)

	return []byte(b.String())
}

// decodeChecks returns the number of context checks of one decode of doc
// that is not canceled.
func decodeChecks(t *testing.T, doc []byte) int {
	t.Helper()

	ctx := &countCtx{calls: 0, cancelAt: 0}

	if _, err := decodeDeployment(ctx, doc); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return ctx.calls
}

// readChecks returns the number of context checks that a bare decoder makes
// when it reads doc through the reader of the decode: one for each Read.
func readChecks(t *testing.T, doc []byte) int {
	t.Helper()

	ctx := &countCtx{calls: 0, cancelAt: 0}

	dec := json.NewDecoder(ctxread.NewReader(ctx, bytes.NewReader(doc)))
	dec.UseNumber()

	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode: %v", err)
	}

	return ctx.calls
}

// TestDecodeDeploymentChecksTheContext proves that the decode checks the
// context once for each chunk that it reads and once after the decode, and
// that it stops at the first check that finds the context ended.
func TestDecodeDeploymentChecksTheContext(t *testing.T) {
	t.Parallel()

	doc := cancelDeployment(2000, 500)

	total := decodeChecks(t, doc)
	if reads := readChecks(t, doc); total != reads+1 {
		t.Fatalf("the decode checked the context %d times, want %d: one for each of %d reads and one after the decode",
			total, reads+1, reads)
	}

	if minimum := len(doc)/ctxread.ChunkSize + 1; total < minimum {
		t.Fatalf(
			"a decode of %d bytes checked the context %d times, want at least %d: one for each chunk and one after",
			len(doc),
			total,
			minimum,
		)
	}

	for _, k := range []int{1, total / 2, total - 1, total} {
		ctx := &countCtx{calls: 0, cancelAt: k}

		_, err := decodeDeployment(ctx, doc)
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

// TestListStateResourcesChecksEachStep proves that the list checks the context
// in the decode of both documents and once for each resource of both loops,
// and that a cancel at any check stops the list with the error of the
// context. A canceled decode of the previous state is not a previous state
// that does not decode: the list stops and does not go on with no marks.
func TestListStateResourcesChecksEachStep(t *testing.T) {
	t.Parallel()

	const resources = 150

	doc := cancelDeployment(resources, 40)
	perDecode := decodeChecks(t, doc)

	full := &countCtx{calls: 0, cancelAt: 0}
	if _, err := ListStateResources(full, doc, doc, StateListQuery{Cursor: "", Limit: 10, Filter: ""}); err != nil {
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

		_, err := ListStateResources(ctx, doc, doc, StateListQuery{Cursor: "", Limit: 10, Filter: ""})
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
// list of a deployment near the checkpoint size cap stops in the decode: at
// the third check, after it read at most two chunks of the document.
func TestListStateResourcesNearTheSizeCapStopsInTheDecode(t *testing.T) {
	t.Parallel()

	const pad = 4000

	doc := cancelDeployment(DefaultMaxCheckpointBytes*95/100/(pad+90), pad)
	if len(doc) < DefaultMaxCheckpointBytes*9/10 || len(doc) > DefaultMaxCheckpointBytes {
		t.Fatalf("the test document has %d bytes, want near the cap of %d", len(doc), DefaultMaxCheckpointBytes)
	}

	ctx := &countCtx{calls: 0, cancelAt: 3}

	_, err := ListStateResources(ctx, doc, nil, StateListQuery{Cursor: "", Limit: 10, Filter: ""})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "decode deployment: read stopped") {
		t.Fatalf("err = %v, want context.Canceled from the read of the decode", err)
	}

	if ctx.calls != 3 {
		t.Fatalf("the list checked the context %d times, want 3: it read at most %d of %d bytes",
			ctx.calls, 2*ctxread.ChunkSize, len(doc))
	}
}

// TestListStateResourcesStopsOnACanceledRequest proves that a list with a
// context that has ended returns the error of the context and no page.
func TestListStateResourcesStopsOnACanceledRequest(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	page, err := ListStateResources(ctx, cancelDeployment(3, 1), nil, StateListQuery{Cursor: "", Limit: 10, Filter: ""})
	if !errors.Is(err, context.Canceled) || len(page.Resources) != 0 {
		t.Fatalf("list = %d resources, %v, want none and context.Canceled", len(page.Resources), err)
	}
}
