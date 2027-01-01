package sqlite

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// White-box: only a row that something outside the store changed reaches the
// load of a pass in the transaction of a use, and a black-box test cannot
// change a row.
//
// TestUseOfAChangedPassRowFails stores a pass, changes its reason to a text
// with a line break, and uses it. The load of the row refuses the text, so the
// use fails with gate.ErrUnavailable and the pass stays unused.
func TestUseOfAChangedPassRowFails(t *testing.T) {
	t.Parallel()

	s := openInternalTemplated(t)
	at := time.UnixMilli(1_700_000_000_000).UTC()
	ns := namespace.Name("bg-" + ident.NewID("")[:8])

	created := namespace.Namespace{
		ID: namespace.ID("ns-" + ns.String()), CreatedAt: at, Name: ns, PrimaryInstallation: "eu-west",
		FailoverVersion: 1, Overrides: namespace.Overrides{Forced: false, Unlocked: false},
	}

	if err := s.CreateNamespace(t.Context(), created); err != nil {
		t.Fatalf("create namespace: %v", err)
	}

	fence := namespace.Fence{Namespace: ns, FailoverVersion: 1}

	unit, err := identity.UnitObject("opentofu", ns, "web")
	if err != nil {
		t.Fatal(err)
	}

	key, err := gate.NewBreakGlassKey("prn-alice", unit.WithUnitID("ws-web"), gate.OperationApply)
	if err != nil {
		t.Fatal(err)
	}

	p, err := gate.NewBreakGlassPass("incident 42", key, gate.NewRecordID(), at)
	if err != nil {
		t.Fatal(err)
	}

	entry := audit.Entry{
		At: at, Namespace: ns, Subject: "alice", IDPSubject: "", TokenID: "", Action: gate.BreakGateErrorAction,
		Object: unit.String(), Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "",
		UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindOverride, Outcome: audit.OutcomeSuccess,
		RequestID: "", ObjectID: "ws-web", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0,
		PrincipalKind: audit.PrincipalKindPerson, JobID: "", Reason: "", Origin: nil,
	}

	var refused gate.Record

	refused.ID, refused.Namespace, refused.At, refused.LastAt = p.Record(), ns, at, at
	refused.Point, refused.Change.Kind = gate.PointStateWrite, gate.ChangeStateWrite
	refused.Subject, refused.Count, refused.Result = "alice", 1, gate.ResultError

	if err = s.Records().Put(t.Context(), refused, fence); err != nil {
		t.Fatalf("Records().Put = %v", err)
	}

	if err = s.IssueBreakGlassPass(t.Context(), p, fence, entry); err != nil {
		t.Fatalf("IssueBreakGlassPass = %v", err)
	}

	_, err = s.conn.ExecContext(
		t.Context(),
		`UPDATE gate_break_glass_passes SET reason = ? WHERE id = ?`,
		"line one\nline two",
		p.ID(),
	)
	if err != nil {
		t.Fatalf("change the row: %v", err)
	}

	var facts gate.Facts

	rec := gate.Record{
		OnlyGateErrors: false, Access: nil,
		SubjectID: "",
		ID:        gate.NewRecordID(),
		Point:     gate.PointStateWrite,
		Change:    gate.ChangeRef{Kind: gate.ChangeStateWrite, ID: ""},
		Namespace: ns,
		At:        at,
		Subject:   "alice",
		Schema: gate.SchemaVersion{
			Subject: "",
			Major:   0,
			Minor:   0,
		},
		PathSets: nil,
		Units: []gate.UnitResult{
			{
				Unit:   gate.UnitRef{Object: unit},
				UnitID: "",
				Facts:  facts,
				Digest: "",
				Gates:  nil,
				Cause:  "",
				Result: gate.ResultWarn,
			},
		},
		Requirements: nil,
		Warnings:     nil,
		AutoApply:    false,
		Controls:     nil,
		BreakGlass:   p.ID(),
		Result:       gate.ResultWarn,
		Action:       "",
		Count:        1,
		LastAt:       at,
	}

	_, err = s.UseBreakGlassPass(t.Context(), key, rec, fence, func(gate.BreakGlassPass) error { return nil })
	if !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("UseBreakGlassPass(changed row) = %v, want gate.ErrUnavailable", err)
	}

	var used int64
	err = s.conn.QueryRowContext(t.Context(), `SELECT used_at_ms FROM gate_break_glass_passes WHERE id = ?`, p.ID()).
		Scan(&used)
	if err != nil {
		t.Fatal(err)
	}

	if used != 0 {
		t.Errorf("used_at_ms = %d, want 0: a failed use leaves the pass unused", used)
	}
}
