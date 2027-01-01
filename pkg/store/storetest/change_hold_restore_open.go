package storetest

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
)

type holdSwapDomain interface {
	notify.Outbox
	SetHoldSwapFailure(err error)
}

func testRestoreOpenings(t *testing.T, src, dst ChangeHoldRestoreWorld) {
	t.Helper()
	id := seedRestoreUnit(t, src)
	owner, err := src.Workspaces.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	row := func(unit, job, end string) string {
		return strings.Replace(restoreHoldRow(unit, job, end), "ns-old", owner.ID.String(), 1)
	}
	src.Exec(t, row(id, "job-backup", holdRuns))
	src.Exec(t, row(id, "job-open", holdIsOpen))
	src.Exec(t, row(id, "job-ended", holdConfirmed))
	src.Exec(t, row(id, "job-later", holdRuns))
	src.Exec(t, row(id, "job-released", holdRuns))
	src.Exec(t, restoreHoldRow(id, "job-wrong-backup", holdRuns))
	src.Exec(t, strings.Replace(row(id, "job-tool", holdRuns), "opentofu", "pulumi", 1))
	dst.Exec(t, row(id, "job-later", holdIsOpen))
	dst.Exec(t, row(id, "job-released", holdReleased))
	dst.Exec(t, row(id, "job-live", holdRuns))
	dst.Exec(t, row("ws-absent", "job-orphan", holdRuns))
	dst.Exec(t, restoreHoldRow(id, "job-wrong-live", holdRuns))
	before := dst.Holds(t)
	files, sum, descs := PortableFiles(t, src.Store)
	stage := func() {
		_, stageErr := dst.Store.StagePortable(
			t.Context(),
			PortableOpener(files),
			backup.WantOf(sum),
			descs,
			StageAs(t, dst.Store),
		)
		if stageErr != nil {
			t.Fatal(stageErr)
		}
	}
	stage()
	domain, ok := dst.Domain.(holdSwapDomain)
	if !ok {
		t.Fatal("the test domain has no swap fault or outbox")
	}
	fault := errSwapFault
	domain.SetHoldSwapFailure(fault)
	applyErr := dst.Store.ApplyStaging(t.Context())
	domain.SetHoldSwapFailure(nil)
	if !errors.Is(applyErr, fault) || !slices.Equal(dst.Holds(t), before) {
		t.Fatalf("failed swap changed live holds or missed fault: %v", applyErr)
	}
	scopes, scopeErr := domain.Scopes(t.Context(), "restore-test")
	if scopeErr != nil || len(scopes) != 0 {
		t.Fatalf("outbox after failure: %v, %v", scopes, scopeErr)
	}
	if retryErr := dst.Store.ApplyStaging(t.Context()); retryErr != nil {
		t.Fatal(retryErr)
	}
	checkRestoreRecords(t, dst, domain, id, []string{"job-backup", "job-live"})
	// An identical backup rolls the outbox and audit back to their snapshot.
	// The installation already has the openings. Never recreate these events.
	stage()
	if repeatErr := dst.Store.ApplyStaging(t.Context()); repeatErr != nil {
		t.Fatal(repeatErr)
	}
	checkRestoreRecords(t, dst, domain, id, nil)
}

func checkRestoreRecords(t *testing.T, dst ChangeHoldRestoreWorld, outbox notify.Outbox, unit string, want []string) {
	t.Helper()
	ns, err := dst.Workspaces.GetNamespace(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	notices, err := outbox.After(t.Context(), notify.NewNamespaceScope(ns.ID, ns.Name), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	all, err := dst.Domain.AuditEntries(t.Context(), ns.Name)
	if err != nil {
		t.Fatal(err)
	}
	events := restoredHoldNotices(t, notices, unit)
	entries := restoredHoldAudits(t, all, unit, ns.Fence().FailoverVersion)
	slices.Sort(events)
	slices.Sort(entries)
	if !slices.Equal(events, want) || !slices.Equal(entries, want) {
		t.Fatalf("events %v, entries %v, want %v", events, entries, want)
	}
}

func restoredHoldNotices(t *testing.T, notices []notify.Notification, unit string) []string {
	t.Helper()
	var events []string
	for i := range notices {
		n := &notices[i]
		if n.Type != notify.JobEndNotConfirmed {
			continue
		}
		job := n.Attributes["job.id"]
		if n.Severity != notify.SeverityCritical || n.ObjectID != unit || n.Attributes["hold.reason"] != "restored" ||
			n.DedupeKey != job+"/1/end-not-confirmed" {
			t.Errorf("wrong opening notice for %s", job)
		}
		events = append(events, job)
	}
	return events
}

func restoredHoldAudits(t *testing.T, all []audit.Entry, unit string, version int64) []string {
	t.Helper()
	var entries []string
	for i := range all {
		e := &all[i]
		if !strings.HasPrefix(e.Reason, "change-hold.open:") {
			continue
		}
		if e.Reason != "change-hold.open: restored" || e.PrincipalKind != audit.PrincipalKindService ||
			e.Kind != audit.KindChange ||
			e.Action != string(identity.ActionJobReconcile) ||
			e.ObjectID != unit ||
			e.FenceVersion != version {
			t.Errorf("wrong opening audit for %s", e.JobID)
		}
		entries = append(entries, e.JobID)
	}
	return entries
}
