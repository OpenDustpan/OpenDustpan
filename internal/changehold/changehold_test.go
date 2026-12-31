package changehold_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
)

const (
	jobA  = "job-a"
	token = 7
)

func at(minute int) time.Time {
	return time.Date(2026, time.December, 26, 12, minute, 0, 0, time.UTC)
}

// running returns a hold of jobA that began at minute 0.
func running() changehold.Hold {
	return changehold.Hold{
		UnitID: "unit-1", Cause: changehold.CauseEndNotConfirmed, Job: jobA, Phase: 1,
		Operation: "op-1", Token: token, StartedAt: at(0),
		OpenedAt: time.Time{}, OpenCode: "", EndedAt: time.Time{}, EndKind: "", EndedBy: "", EndReason: "",
		StateStored:        false,
		StateRefused:       false,
		BaseStateVersionID: "",
	}
}

func opened() changehold.Hold {
	h := running()
	h.OpenedAt, h.OpenCode = at(3), changehold.OpenLeaseEnded

	return h
}

func released() changehold.Hold {
	h := opened()
	h.EndedAt, h.EndKind, h.EndedBy, h.EndReason = at(4), changehold.EndReleased, "user:omar", "checked"

	return h
}

func confirmed() changehold.Hold {
	h := running()
	h.EndedAt, h.EndKind = at(2), changehold.EndConfirmed

	return h
}

// TestBlocks checks each answer of the rule. The lease ends at minute 5.
func TestBlocks(t *testing.T) {
	t.Parallel()

	live := changehold.Lease{Token: token, Until: at(5)}
	noLease := changehold.Lease{Token: 0, Until: time.Time{}}
	other := changehold.Write{Job: "", NewClaim: false}
	otherClaim := changehold.Write{Job: "job-b", NewClaim: true}
	own := changehold.Write{Job: jobA, NewClaim: false}

	cases := map[string]struct {
		hold     changehold.Hold
		write    changehold.Write
		lease    changehold.Lease
		hasClaim bool
		now      time.Time
		want     bool
	}{
		"own write while the job runs":         {running(), own, live, false, at(1), false},
		"lock of another during a claim":       {running(), other, live, true, at(1), true},
		"lock of another with no claim":        {running(), other, live, false, at(1), true},
		"claim of another during a claim":      {running(), otherClaim, live, true, at(1), false},
		"claim of another with no claim":       {running(), otherClaim, live, false, at(1), true},
		"last instant of the lease, own write": {running(), own, live, false, at(5).Add(-1), false},
		"end of the lease, own write":          {running(), own, live, true, at(5), true},
		"end of the lease, claim of another":   {running(), otherClaim, live, true, at(5), true},
		"no operation":                         {running(), own, noLease, true, at(1), true},
		"lease of a later claim of the operation": {
			running(),
			own,
			changehold.Lease{Token: token + 1, Until: at(5)},
			true,
			at(1),
			true,
		},
		"open hold, own write with a live lease": {opened(), own, live, true, at(4), true},
		"open hold, claim of another":            {opened(), otherClaim, live, true, at(4), true},
		"released":                               {released(), other, noLease, false, at(9), false},
		"confirmed":                              {confirmed(), other, noLease, false, at(9), false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := changehold.Standing{Lease: tc.lease, HasClaim: tc.hasClaim, Now: tc.now}
			if got := tc.hold.Blocks(tc.write, s); got != tc.want {
				t.Errorf("Blocks = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestValidate checks that a damaged row fails, so that its unit stays held.
func TestValidate(t *testing.T) {
	t.Parallel()

	for name, h := range map[string]changehold.Hold{
		"running": running(), "opened": opened(), "released": released(), "confirmed": confirmed(),
	} {
		if err := h.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	damaged := map[string]func(h *changehold.Hold){
		"no unit":                    func(h *changehold.Hold) { h.UnitID = "" },
		"a dot in the unit ID":       func(h *changehold.Hold) { h.UnitID = "ws.1" },
		"a newline in the unit ID":   func(h *changehold.Hold) { h.UnitID = "ws\n1" },
		"a unit ID that is too long": func(h *changehold.Hold) { h.UnitID = strings.Repeat("a", 129) },
		"no job":                     func(h *changehold.Hold) { h.Job = "" },
		"no operation":               func(h *changehold.Hold) { h.Operation = "" },
		"unknown cause":              func(h *changehold.Hold) { h.Cause = "other" },
		"negative phase":             func(h *changehold.Hold) { h.Phase = -1 },
		"no claim":                   func(h *changehold.Hold) { h.Token = 0 },
		"no start":                   func(h *changehold.Hold) { h.StartedAt = time.Time{} },
		"code with no time":          func(h *changehold.Hold) { h.OpenCode = changehold.OpenCanceled },
		"time with no code":          func(h *changehold.Hold) { h.OpenedAt = at(1) },
		"unknown code":               func(h *changehold.Hold) { h.OpenedAt, h.OpenCode = at(1), "other" },
		"end with no kind":           func(h *changehold.Hold) { h.EndedAt = at(1) },
		"unknown end":                func(h *changehold.Hold) { h.EndedAt, h.EndKind = at(1), "other" },
		"confirmed with no time":     func(h *changehold.Hold) { h.EndKind = changehold.EndConfirmed },
		"confirmed with a person":    func(h *changehold.Hold) { *h = confirmed(); h.EndedBy = "user:omar" },
		"confirmed after an opening": func(h *changehold.Hold) { *h = opened(); h.EndedAt, h.EndKind = at(4), changehold.EndConfirmed },
		"released with no reason":    func(h *changehold.Hold) { *h = released(); h.EndReason = "" },
		"released with no person":    func(h *changehold.Hold) { *h = released(); h.EndedBy = "" },
		"released with no opening":   func(h *changehold.Hold) { *h = released(); h.OpenedAt, h.OpenCode = time.Time{}, "" },
	}

	for name, damage := range damaged {
		h := running()
		damage(&h)

		if err := h.Validate(); !errors.Is(err, changehold.ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
}

func TestEndedByItself(t *testing.T) {
	t.Parallel()

	for code, want := range map[int]bool{
		-1: false, 0: true, 1: true, 128: true, 129: false, 137: false, 143: false, 159: false, 160: true, 255: true,
	} {
		if got := changehold.EndedByItself(code); got != want {
			t.Errorf("EndedByItself(%d) = %t, want %t", code, got, want)
		}
	}
}

// TestHeldErrorNamesTheCommand checks both texts of the refusal.
func TestHeldErrorNamesTheCommand(t *testing.T) {
	t.Parallel()

	e := &changehold.HeldError{
		Noun: "Workspace", Name: "shop-prod", Namespace: "acme", UnitID: "ws-1", Job: jobA, Running: false,
		OpenCode: "",
	}
	if !errors.Is(e, changehold.ErrHeld) {
		t.Error("the refusal is not ErrHeld")
	}

	command := "opendustpan units release-hold --namespace acme ws-1 --reason TEXT"
	if got := e.Error(); !strings.Contains(got, command) || !strings.Contains(got, jobA) {
		t.Errorf("the refusal = %q, want the job and %q", got, command)
	}

	e.Running = true
	if got := e.Error(); strings.Contains(got, "release-hold") || !strings.Contains(got, jobA) {
		t.Errorf("the refusal of a running job = %q, want the job and no release", got)
	}
}

// TestRefuse gives the rows of the store to the rule with no help from the
// query: the rule itself refuses a damaged row and a row of another unit.
func TestRefuse(t *testing.T) {
	t.Parallel()

	unit := changehold.Unit{Noun: "Workspace", Namespace: "acme", Name: "network", ID: "unit-1"}
	lease := changehold.Lease{Token: token, Until: at(5)}
	row := func(h changehold.Hold) changehold.Row {
		return changehold.Row{Hold: h, Lease: lease, HasClaim: false, AcceptedOutcome: ""}
	}

	damaged := opened()
	damaged.OpenCode = "no-such-code"

	foreign := released()
	foreign.UnitID = "unit-2"

	cases := map[string]struct {
		want    error
		rows    []changehold.Row
		job     string
		running bool
	}{
		"no hold":          {nil, nil, "", false},
		"released":         {nil, []changehold.Row{row(released())}, "", false},
		"own job runs":     {nil, []changehold.Row{row(running())}, jobA, false},
		"another job runs": {changehold.ErrHeld, []changehold.Row{row(running())}, "job-b", true},
		"open":             {changehold.ErrHeld, []changehold.Row{row(opened())}, "", false},
		"open behind a released one": {
			changehold.ErrHeld,
			[]changehold.Row{row(released()), row(opened())},
			"",
			false,
		},
		"damaged":                           {changehold.ErrInvalid, []changehold.Row{row(damaged)}, "", false},
		"a row of another unit, also ended": {changehold.ErrInvalid, []changehold.Row{row(foreign)}, "", false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := changehold.Refuse(tc.rows, changehold.Write{Job: tc.job, NewClaim: false}, unit, at(1))
			if !errors.Is(err, tc.want) {
				t.Fatalf("Refuse = %v, want %v", err, tc.want)
			}

			var held *changehold.HeldError
			if errors.As(err, &held) && (held.Running != tc.running || held.Job != jobA || held.UnitID != unit.ID) {
				t.Fatalf("refusal = %+v, want running %t, the job %s and the unit %s", held, tc.running, jobA, unit.ID)
			}
		})
	}
}

// TestRefusePulumiCancel checks both ways a hold can open. A reported loss
// blocks even before the lease ends. An expired lease needs no report.
func TestRefusePulumiCancel(t *testing.T) {
	t.Parallel()

	unit := changehold.Unit{Noun: "Stack", Namespace: "acme", Name: "web/prod", ID: "unit-1"}
	live := changehold.Row{
		Hold: running(), Lease: changehold.Lease{Token: token, Until: at(5)}, HasClaim: false, AcceptedOutcome: "",
	}
	rows := []changehold.Row{live}
	if err := changehold.RefuseOpen(rows, unit, at(4)); err != nil {
		t.Fatalf("cancel with a live lease: %v", err)
	}
	if err := changehold.RefuseOpen(rows, unit, at(5)); !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("cancel at the lease deadline = %v, want a refusal", err)
	}

	lost := live
	lost.Hold = opened()
	lost.Hold.Job = "job-b"
	lost.Hold.OpenCode = changehold.OpenLeaseLost
	err := changehold.RefuseOpen([]changehold.Row{live, lost}, unit, at(4))
	if !errors.Is(err, changehold.ErrHeld) {
		t.Fatalf("cancel with an open hold after a live one = %v, want a refusal", err)
	}
}

func TestRefuseOpen(t *testing.T) {
	t.Parallel()

	unit := changehold.Unit{Noun: "Workspace", Namespace: "acme", Name: "network", ID: "unit-1"}
	live := changehold.Row{
		Hold:            running(),
		Lease:           changehold.Lease{Token: token, Until: at(5)},
		HasClaim:        false,
		AcceptedOutcome: "",
	}
	other := live
	other.Hold = opened()
	other.Hold.Job = "job-b"

	if err := changehold.RefuseOpen([]changehold.Row{live}, unit, at(1)); err != nil {
		t.Fatalf("live hold = %v, want no open hold", err)
	}

	err := changehold.RefuseOpen([]changehold.Row{live, other}, unit, at(1))
	held, ok := errors.AsType[*changehold.HeldError](err)
	if !ok || held == nil || held.Running || held.Job != other.Hold.Job {
		t.Fatalf("live and open holds = %v, want the open hold", err)
	}
}
