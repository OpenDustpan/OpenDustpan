package triggertest

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/trigger"
)

func caseUnitCap(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	dst := unit(acme, "app")
	const maxTriggers = 20
	for i := range maxTriggers {
		tr := reviewTrigger(trigger.ID(fmt.Sprintf("review-%d", i)), dst)
		tr.Enabled = i != 0
		putAll(t, h, fence, tr)
	}
	putAll(t, h, fence, reviewTrigger("review-0", dst))
	before := audited(t, h)
	err := h.Store.Put(t.Context(), followsTrigger("extra", dst, unit(acme, "net")), fence, auditOf("trigger:put"))
	wantErr(t, "21st trigger", err, trigger.ErrInvalid)
	if err == nil || !strings.Contains(err.Error(), "20") || audited(t, h) != before {
		t.Fatalf("unit cap: %v, want 20 and no write", err)
	}
	rows, err := h.Store.List(t.Context(), dst)
	must(t, "list capped unit", err)
	if len(rows) != maxTriggers {
		t.Fatalf("got %d rows, want 20", len(rows))
	}
}

func caseSourceCap(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	src, other := unit(acme, "net"), unit(acme, "other")
	for i := range 50 {
		putAll(
			t,
			h,
			fence,
			followsTrigger(trigger.ID(fmt.Sprintf("f-%d", i)), unit(acme, fmt.Sprintf("app-%d", i)), src),
		)
	}
	first := followsTrigger("f-0", unit(acme, "app-0"), src)
	move := followsTrigger("moving", unit(acme, "moving"), other)
	putAll(t, h, fence, first, move)
	before := audited(t, h)
	move.Source = src
	err := h.Store.Put(t.Context(), move, fence, auditOf("trigger:put"))
	wantErr(t, "51st follower", err, trigger.ErrInvalid)
	if err == nil || !strings.Contains(err.Error(), "50") || audited(t, h) != before {
		t.Fatalf("source cap: %v, want 50 and no write", err)
	}
	saved, err := h.Store.Get(t.Context(), acme, move.ID)
	must(t, "read after refusal", err)
	if saved.Source != other {
		t.Fatal("refusal changed the old source")
	}
	first.Source = other
	putAll(t, h, fence, first, move)
}

func caseConcurrentCap(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	fence := h.Namespace(t, string(acme))
	dst := unit(acme, "app")
	for i := range 19 {
		putAll(t, h, fence, reviewTrigger(trigger.ID(fmt.Sprintf("review-%d", i)), dst))
	}
	errs := concurrentPuts(t, h, fence, []trigger.Trigger{reviewTrigger("one", dst), reviewTrigger("two", dst)})
	if errs[0] == nil && errors.Is(errs[1], trigger.ErrInvalid) ||
		errs[1] == nil && errors.Is(errs[0], trigger.ErrInvalid) {
		return
	}
	t.Fatalf("last slot: %v, want one success and one invalid trigger", errs)
}
