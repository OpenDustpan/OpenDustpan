package codec_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/stack"
)

func TestJobClaimRowLive(t *testing.T) {
	t.Parallel()

	const nowMs = 1_000

	good := codec.JobClaimRow{
		JobState: "running", Operation: "op-1", OperationState: "running", Owner: "runner-a", Token: 1,
		ExpiresAtMs: nowMs + 1, Fence: 7,
	}

	for _, tc := range []struct {
		change func(r *codec.JobClaimRow)
		name   string
		live   bool
	}{
		{name: "a running job", live: true, change: func(*codec.JobClaimRow) {}},
		{name: "a dispatched job", live: true, change: func(r *codec.JobClaimRow) { r.JobState = "dispatched" }},
		{name: "a canceling job", live: true, change: func(r *codec.JobClaimRow) { r.JobState = "canceling" }},
		{name: "a queued job", live: false, change: func(r *codec.JobClaimRow) { r.JobState = "queued" }},
		{name: "a canceled job", live: false, change: func(r *codec.JobClaimRow) { r.JobState = "canceled" }},
		{name: "no job state", live: false, change: func(r *codec.JobClaimRow) { r.JobState = "" }},
		{name: "an unknown job state", live: false, change: func(r *codec.JobClaimRow) { r.JobState = "paused" }},
		{name: "a pending operation", live: false, change: func(r *codec.JobClaimRow) { r.OperationState = "pending" }},
		{name: "a canceled operation", live: false, change: func(r *codec.JobClaimRow) { r.OperationState = "canceled" }},
		{name: "an unknown operation state", live: false, change: func(r *codec.JobClaimRow) { r.OperationState = "x" }},
		{name: "no operation", live: false, change: func(r *codec.JobClaimRow) { r.Operation = "" }},
		{name: "no owner", live: false, change: func(r *codec.JobClaimRow) { r.Owner = "" }},
		{name: "no claim token", live: false, change: func(r *codec.JobClaimRow) { r.Token = 0 }},
		{name: "a negative claim token", live: false, change: func(r *codec.JobClaimRow) { r.Token = -1 }},
		{name: "a claim that ends now", live: false, change: func(r *codec.JobClaimRow) { r.ExpiresAtMs = nowMs }},
		{name: "a claim with no end", live: false, change: func(r *codec.JobClaimRow) { r.ExpiresAtMs = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := good
			tc.change(&row)

			want := stack.JobClaim{Operation: "", Token: 0, Fence: 0}
			if tc.live {
				want = stack.JobClaim{Operation: "op-1", Token: 1, Fence: 7}
			}

			if got, live := row.Live(nowMs); live != tc.live || got != want {
				t.Fatalf("Live = %+v, %v; want %+v, %v", got, live, want, tc.live)
			}
		})
	}
}
