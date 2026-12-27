// Package storetest checks the protected management port on both databases.
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	pe "opendustpan.org/opendustpan/internal/previewexemption"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// Harness uses real transactions. Exec injects damage outside the port.
type Harness struct {
	Store pe.Store
	NS    namespace.Namespace
	Other namespace.Namespace
	Exec  func(string)
	Audit func() []audit.Entry
}

var (
	errCanary = errors.New("secret Canary")
	zero      pe.Grant
)

func refused(err error) bool {
	return errors.Is(err, pe.ErrUnavailable) && err.Error() == pe.ErrUnavailable.Error()
}

func allow(context.Context) error { return nil }

// Run exercises the same inputs and refusals on both adapters.
func Run(t *testing.T, h Harness) {
	t.Helper()
	const start = 1800000000000
	const transitions = 2
	at := time.UnixMilli(start).UTC()
	a := pe.Access{Fence: h.NS.Fence(), ActorID: "prn-Writer", At: at, Check: allow}
	r := pe.Record{
		Scope: pe.Scope{
			NamespaceID: string(h.NS.ID),
			UnitID:      "ws-net",
			RuleID:      "Rule",
			Revision:    "v1",
			ClassID:     "Class",
		},
		PrincipalID: "prn-Reader",
		CreatorID:   a.ActorID,
		Created:     at,
		Reason:      "protected Canary",
		Expiry:      pe.Dated,
		End:         at.Add(time.Hour),
	}
	ctx := t.Context()
	before := len(h.Audit())
	badWrites(t, h, a, r)
	dependencies(t, h, a, r)
	h.Exec("ALTER TABLE audit_entries RENAME TO missing_audit")
	deniedCreate(t, h, a, r)
	h.Exec("ALTER TABLE missing_audit RENAME TO audit_entries")
	empty(t, h, a, r.Scope)
	g, err := h.Store.Create(ctx, a, r)
	if err != nil || g.ID == "" || g.Record != r {
		t.Fatal("create failed")
	}
	checkAudit(t, h, before+1, g, "create")
	deniedCreate(t, h, a, r)
	isolation(t, h, a, g)
	actorReads(t, h, a, g)
	h.Exec("ALTER TABLE audit_entries RENAME TO missing_audit")
	if !refused(h.Store.Revoke(ctx, a, g)) {
		t.Fatal("revoke without audit")
	}
	h.Exec("ALTER TABLE missing_audit RENAME TO audit_entries")
	damaged(t, h, a, g)
	if len(h.Audit()) != before+1 {
		t.Fatal("refusal wrote audit")
	}
	a.At = r.End
	got, err := h.Store.List(ctx, a, r.Scope)
	if err != nil || len(got) != 1 || got[0] != g {
		t.Fatal("lost expiry snapshot")
	}
	e, err := pe.New(got[0].Record)
	if err != nil || e.Due(a.At, 0).Kind != pe.Lapse {
		t.Fatal("missing lapse at exclusive end")
	}
	if h.Store.Revoke(ctx, a, g) != nil {
		t.Fatal("revoke failed")
	}
	checkAudit(t, h, before+transitions, g, "revoke")
	empty(t, h, a, r.Scope)
	replacement(t, h, a, r, g)
}

func checkAudit(t *testing.T, h Harness, n int, g pe.Grant, action string) {
	t.Helper()
	rows := h.Audit()
	if len(rows) != n {
		t.Fatal("unexpected audit count")
	}
	e := rows[0]
	if e.Object != "preview-exemption" || e.Channel != audit.ChannelAPI || e.Kind != audit.KindChange {
		t.Fatal("wrong audit type")
	}
	checkMetadata(t, e)
	if e.Namespace != h.NS.Name || e.Subject != "prn-Writer" || e.Action != "preview-exemption."+action ||
		e.ObjectID != g.ID || e.Outcome != audit.OutcomeSuccess || e.Reason != string(g.Record.Expiry) || len(e.Changes) != 0 {
		t.Fatal("wrong audit binding")
	}
}

func empty(t *testing.T, h Harness, a pe.Access, s pe.Scope) {
	t.Helper()
	if rows, err := h.Store.List(t.Context(), a, s); err != nil || len(rows) != 0 {
		t.Fatal("unexpected disclosure")
	}
}

func deniedCreate(t *testing.T, h Harness, a pe.Access, r pe.Record) {
	t.Helper()
	if g, err := h.Store.Create(t.Context(), a, r); !refused(err) || g != zero {
		t.Fatal("create did not fail closed")
	}
}

func badWrites(t *testing.T, h Harness, a pe.Access, r pe.Record) {
	t.Helper()
	for _, change := range []func(*pe.Record){
		func(x *pe.Record) { x.Reason = " " }, func(x *pe.Record) { x.Expiry = pe.NoExpiry },
		func(x *pe.Record) { x.End = x.End.Add(time.Nanosecond) }, func(x *pe.Record) { x.CreatorID = x.PrincipalID },
		func(x *pe.Record) { x.Created = x.Created.Add(-time.Second) }, func(x *pe.Record) { x.PrincipalID = "prn-Missing" },
		func(x *pe.Record) { x.Scope.UnitID = "ws-globex-net" }, func(x *pe.Record) { x.Scope.NamespaceID = string(h.Other.ID) },
	} {
		bad := r
		change(&bad)
		deniedCreate(t, h, a, bad)
	}
	empty(t, h, a, r.Scope)
}

func isolation(t *testing.T, h Harness, a pe.Access, g pe.Grant) {
	t.Helper()
	ctx := t.Context()
	for _, change := range []func(*pe.Access){
		func(x *pe.Access) { x.Check = nil }, func(x *pe.Access) { x.Check = func(context.Context) error { return errCanary } },
		func(x *pe.Access) { x.Fence.FailoverVersion++ }, func(x *pe.Access) { x.Fence = h.Other.Fence() },
	} {
		bad := a
		change(&bad)
		fresh := g.Record
		fresh.Scope.Revision = "v2"
		deniedCreate(t, h, bad, fresh)
		if rows, err := h.Store.List(ctx, bad, g.Record.Scope); !refused(err) || rows != nil {
			t.Fatal("list leaked")
		}
		if !refused(h.Store.Revoke(ctx, bad, g)) {
			t.Fatal("revoke accepted")
		}
	}
	for _, change := range []func(*pe.Scope){
		func(x *pe.Scope) { x.RuleID = "rule" }, func(x *pe.Scope) { x.Revision = "V1" },
		func(x *pe.Scope) { x.ClassID = "class" }, func(x *pe.Scope) { x.UnitID = "ws-blank" },
	} {
		s := g.Record.Scope
		change(&s)
		empty(t, h, a, s)
	}
}

func damaged(t *testing.T, h Harness, a pe.Access, g pe.Grant) {
	t.Helper()
	for _, pair := range [][2]string{
		{"id = 'pex-00000000000000000000'", "id = '" + g.ID + "'"},
		{"created_at_ms = created_at_ms + 1", "created_at_ms = created_at_ms - 1"},
		{"creator_id = 'bad'", "creator_id = 'prn-Writer'"},
		{"reason = ''", "reason = 'protected Canary'"},
		{"end_ms = created_at_ms", "end_ms = created_at_ms + 3600000"},
		{"expiry = 'NO_EXPIRY'", "expiry = 'dated'"},
		{"principal_id = 'bad'", "principal_id = 'prn-Reader'"},
	} {
		h.Exec("UPDATE preview_exemptions SET " + pair[0])
		if rows, err := h.Store.List(t.Context(), a, g.Record.Scope); !refused(err) || rows != nil {
			t.Fatal("damaged row served")
		}
		if !refused(h.Store.Revoke(t.Context(), a, g)) {
			t.Fatal("damaged row revoked")
		}
		h.Exec("UPDATE preview_exemptions SET " + pair[1])
	}
}

func replacement(t *testing.T, h Harness, a pe.Access, r pe.Record, old pe.Grant) {
	t.Helper()
	r.Expiry = pe.NoExpiry
	r.End = time.Time{}
	r.Created = a.At
	ctx := t.Context()
	g, err := h.Store.Create(ctx, a, r)
	if err != nil || g.ID == old.ID {
		t.Fatal("replacement failed")
	}
	n := len(h.Audit())
	old.Record = g.Record
	if !refused(h.Store.Revoke(ctx, a, old)) {
		t.Fatal("stale generation")
	}
	old = g
	old.Record.Reason = "other"
	if !refused(h.Store.Revoke(ctx, a, old)) {
		t.Fatal("stale snapshot")
	}
	rows, err := h.Store.List(ctx, a, r.Scope)
	if err != nil || len(rows) != 1 || rows[0] != g || len(h.Audit()) != n {
		t.Fatal("replacement changed")
	}
}

func dependencies(t *testing.T, h Harness, a pe.Access, r pe.Record) {
	t.Helper()
	for _, id := range []string{a.ActorID, r.PrincipalID} {
		for _, col := range []string{"disabled_at_ms", "deleted_at_ms", "namespace_id"} {
			val := "1"
			if col == "namespace_id" {
				val = "'" + string(h.Other.ID) + "'"
			}
			set := "UPDATE principals SET " + col + " = "
			where := " WHERE id = '" + id + "'"
			h.Exec(set + val + where)
			deniedCreate(t, h, a, r)
			h.Exec(set + "NULL" + where)
		}
	}
	h.Exec("ALTER TABLE principals RENAME TO missing_principals")
	deniedCreate(t, h, a, r)
	h.Exec("ALTER TABLE missing_principals RENAME TO principals")
	empty(t, h, a, r.Scope)
}

func actorReads(t *testing.T, h Harness, a pe.Access, g pe.Grant) {
	t.Helper()
	ctx := t.Context()
	for _, pair := range [][2]string{
		{"UPDATE principals SET disabled_at_ms=1 WHERE id='prn-Writer'", "UPDATE principals SET disabled_at_ms=NULL WHERE id='prn-Writer'"},
		{"ALTER TABLE principals RENAME TO missing_principals", "ALTER TABLE missing_principals RENAME TO principals"},
		{"ALTER TABLE workspaces RENAME TO missing_units", "ALTER TABLE missing_units RENAME TO workspaces"},
		{"ALTER TABLE preview_exemptions RENAME TO missing_records", "ALTER TABLE missing_records RENAME TO preview_exemptions"},
	} {
		h.Exec(pair[0])
		if grants, err := h.Store.List(ctx, a, g.Record.Scope); !refused(err) || grants != nil {
			t.Fatal("inaccessible list")
		}
		if !refused(h.Store.Revoke(ctx, a, g)) {
			t.Fatal("inaccessible revoke")
		}
		h.Exec(pair[1])
	}
}

func checkMetadata(t *testing.T, e audit.Entry) {
	t.Helper()
	if e.IDPSubject+e.TokenID+e.Version+e.ValuePath+e.SourceIP+e.UserAgent+e.RequestID+e.JobID+e.PrincipalKind != "" ||
		e.ValueCount != nil ||
		e.Origin != nil {
		t.Fatal("unexpected audit metadata")
	}
}
