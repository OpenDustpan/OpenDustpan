package runnerapi_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// Subjects are immutable. Model a stale subject-to-ID mapping at preflight
// without changing the row that the manager passes to PutBound.
type saverSnapshot struct {
	record trigger.SaverRecord
}

func (s saverSnapshot) Saver(context.Context, string) (trigger.SaverRecord, error) {
	return s.record, nil
}

func TestFollowsBindingSaverAtWrite(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		for _, mode := range []string{"disabled", "subject"} {
			t.Run(b.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkLateSaver(t, b, mode)
			})
		}
	}
}

func checkLateSaver(t *testing.T, b backend, mode string) {
	t.Helper()
	session := newFollowsSession(t, b)
	p := newFollowsPlan(t, session.env, session.st, createTokenPool(t, session.env, 0))
	p.wire(t, session.env, session.auth, "manual")
	ctx := t.Context()
	var resolver trigger.SaverResolver = triggersvc.SaverRecords{Records: p.records}
	caller, err := resolver.Saver(ctx, p.row.LastSaver)
	if err != nil {
		t.Fatal(err)
	}
	if mode == "subject" {
		snapshot := caller
		snapshot.ID = "prn-stale"
		resolver = saverSnapshot{record: snapshot}
	} else {
		// Keep the token reach check from rejecting a disabled caller
		// before the binding checks the saver. CheckSave still uses grants.
		caller.Principal.Admin = true
	}
	check, err := trigger.NewSaverCheck(
		trigger.SaverCheckConfig{Resolver: resolver, Authorizer: session.auth, Units: p},
	)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	p.Store = lateBinding{Store: p.Store, before: func(row *trigger.Trigger) {
		calls++
		entry := storetest.ServerChange(followsNow(), principal.Ref(row.LastSaverID))
		if mode == "disabled" {
			if disableErr := p.records.DisablePrincipal(ctx, row.LastSaverID, entry); disableErr != nil {
				t.Fatal(disableErr)
			}
			return
		}
		other, readErr := p.records.GetPrincipal(ctx, caller.ID)
		if readErr != nil {
			t.Fatal(readErr)
		}
		other.ID, other.Subject = row.LastSaverID, "other-saver"
		if createErr := p.records.CreatePrincipal(ctx, other, entry); createErr != nil {
			t.Fatal(createErr)
		}
	}}
	m := p.manager(t, session.auth, check)
	in := trigger.SaveInput{
		Namespace: p.row.Unit.Namespace,
		UnitID:    p.row.Unit.ID,
		Kind:      p.row.Kind,
		Frequency: p.row.Frequency,
		SourceID:  p.row.Source.ID,
		RunAsID:   p.row.RunAsID,
		Enabled:   false,
		Paths:     trigger.StoredPaths(""),
	}
	var info trigger.RequestInfo
	var zero trigger.Trigger
	got, err := m.Replace(ctx, caller.Principal, info, p.row.ID, in)
	if !errors.Is(err, trigger.ErrRunAs) || got != zero || calls != 1 {
		t.Fatal("wrong binding refusal or write stage")
	}
	p.checkUnchanged(t)
}
