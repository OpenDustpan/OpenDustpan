package job_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/job"
)

// TestEntriesNameTheChannelOfTheRequest proves that the entry of a verdict, of
// a cancel, of the cancel of a damaged job and of a redaction has the channel
// of the context: the console for a console session, else the API.
func TestEntriesNameTheChannelOfTheRequest(t *testing.T) {
	t.Parallel()

	calls := map[string]func(context.Context, *testing.T) []audit.Entry{
		"verdict": verdictEntries, "cancel": cancelEntries, "cancel of a damaged job": damagedEntries,
		"redaction": redactionEntries,
	}

	for name, call := range calls {
		for _, want := range []audit.Channel{audit.ChannelConsole, audit.ChannelAPI} {
			t.Run(name+" "+string(want), func(t *testing.T) {
				t.Parallel()

				ctx := t.Context()
				if want == audit.ChannelConsole {
					ctx = audit.WithChannel(ctx, want)
				}

				entries := call(ctx, t)
				if len(entries) != 1 || entries[0].Channel != want {
					t.Fatalf("entries = %+v, want one with the channel %s", entries, want)
				}
			})
		}
	}
}

func verdictEntries(ctx context.Context, t *testing.T) []audit.Entry {
	t.Helper()

	r := approveRig(t, openPolicy())
	r.seed(nil)
	r.authz.allow[string(job.ActionJobCancel)+" "+r.unit.String()] = true

	if _, err := r.svc.Approve(ctx, actorOf("carol"), approveID, job.VerdictReject, noBinding(), "no"); err != nil {
		t.Fatalf("Approve = %v", err)
	}

	return r.store.applyEntries[0]
}

func cancelEntries(ctx context.Context, t *testing.T) []audit.Entry {
	t.Helper()

	r := cancelRig(t)
	r.seed(nil)

	if _, err := r.svc.Cancel(ctx, actorOf("carol"), approveID, "why"); err != nil {
		t.Fatalf("Cancel = %v", err)
	}

	return r.store.applyEntries[0]
}

func damagedEntries(ctx context.Context, t *testing.T) []audit.Entry {
	t.Helper()

	r := damagedRig(t, nil)

	if _, err := r.svc.Cancel(ctx, actorOf("carol"), damagedID, "why"); err != nil {
		t.Fatalf("Cancel = %v", err)
	}

	return r.store.damagedCancels[0].entries
}

func redactionEntries(ctx context.Context, t *testing.T) []audit.Entry {
	t.Helper()

	arts := newSvcArtifacts("token=hunter2")
	r := redactRig(t, arts)
	r.seedLog(nil)

	if _, err := r.svc.RedactLog(ctx, actorOf("carol"), approveID, redactReq("why", "hunter2")); err != nil {
		t.Fatalf("RedactLog = %v", err)
	}

	return arts.entries
}
