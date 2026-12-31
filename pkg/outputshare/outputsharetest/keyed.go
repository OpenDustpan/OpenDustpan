package outputsharetest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

// keyedStatus is the status of the answers that the cases build.
const keyedStatus = 200

var errNoRuleResult = errors.New("the store passed no rule for the answer")

// keyedTime is the time of the replay records.
func keyedTime() time.Time { return time.Date(2025, time.October, 9, 0, 0, 0, 0, time.UTC) }

// keyedReplace is one change of a rule with a replay record.
type keyedReplace struct {
	rig    *ruleRig
	ref    idempotency.Ref
	c      *idempotency.Completion
	change outputshare.Change
	fence  namespace.Fence
	entry  audit.Entry
}

// begin asks for the record of the request at the time at.
func (r *ruleRig) begin(ref idempotency.Ref, at time.Time) idempotency.Result {
	r.t.Helper()

	res, err := r.h.Records.Begin(r.t.Context(), ref, []byte("body"), at)
	if err != nil {
		r.t.Fatalf("Begin: %v", err)
	}

	return res
}

// keyedReplace starts the record of a change of rule at version.
func (r *ruleRig) keyedReplace(rule *outputshare.Rule, version int64) keyedReplace {
	r.t.Helper()

	if r.h.Records == nil {
		r.t.Fatal("the harness has a Store and no Records")
	}

	ref := idempotency.Ref{Principal: "alice", Method: "PUT", Path: "/sharing-rules/a", Key: "k"}

	res := r.begin(ref, keyedTime())
	if res.Outcome != idempotency.Started {
		r.t.Fatalf("Begin = outcome %d, want Started", res.Outcome)
	}

	c := idempotency.NewCompletion(ref, res.Token, func(result any) (idempotency.Answer, error) {
		got, ok := result.(outputshare.Rule)
		if !ok {
			return idempotency.Answer{}, errNoRuleResult
		}

		return idempotency.Answer{
			Status:  keyedStatus,
			Headers: nil,
			Body:    fmt.Appendf(nil, "%s@%d %v", got.ID, got.Version, got.Shares.Plain()),
		}, nil
	})
	fence := r.fence()

	return keyedReplace{
		rig: r, ref: ref, c: c, fence: fence, entry: replaceEntry(fence, rule.Producer, rule.ID),
		change: outputshare.Change{
			Producer: rule.Producer, ID: rule.ID, Version: version, Shares: mustNamed(r.t, []string{plainOutput}, nil),
		},
	}
}

func (k *keyedReplace) run() (outputshare.Rule, error) {
	k.rig.t.Helper()

	return k.rig.h.Store.Replace(
		idempotency.WithCompletion(k.rig.t.Context(), k.c), k.change, k.fence, k.entry,
	)
}

func testSelectionReplaceKeyed(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)

	k := r.keyedReplace(&rule, 1)
	if _, err := k.run(); err != nil {
		t.Fatalf("Replace: %v", err)
	}

	want := fmt.Sprintf("%s@2 %v", rule.ID, []string{plainOutput})

	res := r.begin(k.ref, keyedTime())
	if res.Outcome != idempotency.Replayed || string(res.Answer.Body) != want || !k.c.Stored() {
		t.Fatalf("a repeat = outcome %d with %q, stored %t; want Replayed with %q",
			res.Outcome, res.Answer.Body, k.c.Stored(), want)
	}
}

// testSelectionReplaceKeyLost lets another request take the key before the write.
func testSelectionReplaceKeyLost(t *testing.T, h Harness) {
	t.Helper()

	r := newRuleRig(t, h)
	a, b := r.unit("a", ""), r.unit("b", "")
	rule := r.link(a.Unit, b.Unit)
	k := r.keyedReplace(&rule, 1)

	if res := r.begin(k.ref, keyedTime().Add(idempotency.PendingTTL+time.Second)); res.Outcome != idempotency.Started {
		t.Fatalf("a late Begin = outcome %d, want Started", res.Outcome)
	}

	r.wantReplaceErr(&rule, idempotency.ErrLost, k.run)
}
