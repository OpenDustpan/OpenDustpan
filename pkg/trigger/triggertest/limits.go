package triggertest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/triggerlimit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/trigger"
)

func limitCases() []suiteCase {
	return []suiteCase{
		{"limits: an empty store gives the defaults and no rows", caseLimitDefaults},
		{"limits: counts each saved row of the unit and of the source", caseLimitCounts},
		{"limits: a stored limit is read live", caseLimitLive},
		{"limits: a damaged stored limit fails the read", caseLimitDamaged},
		{"limits: an invalid unit or source is refused", caseLimitInvalid},
		{"limits: the read agrees with the check of put", caseLimitAgreesWithPut},
	}
}

// requireLimits fails the case when the harness does not set Limits and
// SetLimit.
func requireLimits(t *testing.T, h Harness) {
	t.Helper()

	if h.Limits == nil || h.SetLimit == nil {
		t.Fatal("the harness does not set Limits and SetLimit")
	}
}

func usageOf(t *testing.T, h Harness, u, src graph.Unit) trigger.LimitUsage {
	t.Helper()
	requireLimits(t, h)

	got, err := h.Limits.LimitUsage(t.Context(), u, src)
	must(t, "read limit usage", err)

	return got
}

func caseLimitDefaults(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	h.Namespace(t, string(acme))

	got := usageOf(t, h, unit(acme, "app"), unit(acme, "net"))
	want := trigger.LimitUsage{
		UnitLimit: triggerlimit.UnitDefault, UnitCount: 0, SourceLimit: triggerlimit.SourceDefault, SourceCount: 0,
	}

	if got != want {
		t.Fatalf("usage of an empty store: %+v, want %+v", got, want)
	}
}

func caseLimitCounts(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()

	fence := h.Namespace(t, string(acme))
	otherFence := h.Namespace(t, string(other))
	app, net, side := unit(acme, "app"), unit(acme, "net"), unit(acme, "side")

	off := reviewTrigger("review-off", app)
	off.Enabled = false
	offFollower := followsTrigger("follow-off", side, net)
	offFollower.Enabled = false

	putAll(t, h, fence,
		reviewTrigger("review-on", app), off, followsTrigger("follow-on", app, net), offFollower,
		followsTrigger("follow-side", unit(acme, "far"), side))

	// The same unit ID and source ID in another namespace count for that
	// namespace only.
	e := auditOf("trigger:put")
	e.Namespace = other
	err := h.Store.Put(t.Context(), followsTrigger("follow-other", unit(other, "app"), unit(other, "net")),
		otherFence, e)
	must(t, "put in other", err)

	got := usageOf(t, h, app, net)
	if got.UnitCount != 3 || got.SourceCount != 2 {
		t.Fatalf("usage of app and net: %+v, want 3 triggers and 2 followers (also the ones that are off)", got)
	}

	got = usageOf(t, h, side, noUnit())
	if got.UnitCount != 1 || got.SourceCount != 0 {
		t.Fatalf("usage of side with no source: %+v, want 1 trigger and 0 followers", got)
	}

	got = usageOf(t, h, unit(other, "app"), unit(other, "net"))
	if got.UnitCount != 1 || got.SourceCount != 1 {
		t.Fatalf("usage in other: %+v, want 1 trigger and 1 follower", got)
	}
}

func caseLimitLive(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	h.Namespace(t, string(acme))
	requireLimits(t, h)

	h.SetLimit(t, triggerlimit.UnitKey, "3")
	h.SetLimit(t, triggerlimit.SourceKey, "7")

	got := usageOf(t, h, unit(acme, "app"), unit(acme, "net"))
	if got.UnitLimit != 3 || got.SourceLimit != 7 {
		t.Fatalf("usage after a change of the limits: %+v, want 3 and 7", got)
	}

	h.SetLimit(t, triggerlimit.UnitKey, "4")

	if got := usageOf(t, h, unit(acme, "app"), noUnit()); got.UnitLimit != 4 || got.SourceLimit != 7 {
		t.Fatalf("usage after a second change: %+v, want 4 and 7", got)
	}
}

func caseLimitDamaged(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	h.Namespace(t, string(acme))
	requireLimits(t, h)
	limits := h.Limits

	for _, key := range []string{triggerlimit.UnitKey, triggerlimit.SourceKey} {
		for _, value := range []string{"0", "-1", "07", "x", ""} {
			h.SetLimit(t, key, value)

			_, err := limits.LimitUsage(t.Context(), unit(acme, "app"), unit(acme, "net"))
			if err == nil {
				t.Fatalf("stored %s %q: the read passed, want an error", key, value)
			}

			if _, ok := errors.AsType[*trigger.LimitError](err); ok {
				t.Fatalf("stored %s %q: %v, want a read error and no limit error", key, value, err)
			}
		}

		// A valid value again, so that the next key is the only damaged one.
		h.SetLimit(t, key, "5")
	}
}

func caseLimitInvalid(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()
	h.Namespace(t, string(acme))
	requireLimits(t, h)
	limits := h.Limits

	tests := []struct {
		name      string
		u, source graph.Unit
	}{
		{"zero unit", noUnit(), noUnit()},
		{"unit with no tool", graph.Unit{Namespace: acme, Tool: "", ID: "app"}, noUnit()},
		{"unit with a bad namespace", unit("Bad Name", "app"), noUnit()},
		{"source with no ID", unit(acme, "app"), graph.Unit{Namespace: acme, Tool: toolOpenTofu, ID: ""}},
		{"source of another namespace", unit(acme, "app"), unit(other, "net")},
	}

	for _, tc := range tests {
		_, err := limits.LimitUsage(t.Context(), tc.u, tc.source)
		wantErr(t, tc.name, err, trigger.ErrInvalid)
	}
}

func caseLimitAgreesWithPut(t *testing.T, h Harness, _ *Recorder) {
	t.Helper()

	fence := h.Namespace(t, string(acme))
	requireLimits(t, h)
	h.SetLimit(t, triggerlimit.UnitKey, "2")
	h.SetLimit(t, triggerlimit.SourceKey, "1")

	app, net := unit(acme, "app"), unit(acme, "net")
	putAll(t, h, fence, reviewTrigger("one", app), followsTrigger("two", app, net))

	extra := reviewTrigger("three", app)
	err := trigger.CheckLimits(usageOf(t, h, app, noUnit()), &extra, nil)

	limitErr, ok := errors.AsType[*trigger.LimitError](err)
	if !ok || limitErr.Followers || limitErr.Limit != 2 {
		t.Fatalf("check of a third trigger: %v, want the unit limit 2", err)
	}

	putErr := h.Store.Put(t.Context(), extra, fence, auditOf("trigger:put"))
	if _, isLimit := errors.AsType[*trigger.LimitError](putErr); !isLimit {
		t.Fatalf("put of a third trigger: %v, want a limit error as the read gave", putErr)
	}

	follower := followsTrigger("follower", unit(acme, "web"), net)
	err = trigger.CheckLimits(usageOf(t, h, follower.Unit, net), &follower, nil)

	limitErr, ok = errors.AsType[*trigger.LimitError](err)
	if !ok || !limitErr.Followers || limitErr.Limit != 1 {
		t.Fatalf("check of a second follower: %v, want the follower limit 1", err)
	}

	putErr = h.Store.Put(t.Context(), follower, fence, auditOf("trigger:put"))
	if _, isLimit := errors.AsType[*trigger.LimitError](putErr); !isLimit {
		t.Fatalf("put of a second follower: %v, want a limit error as the read gave", putErr)
	}
}
