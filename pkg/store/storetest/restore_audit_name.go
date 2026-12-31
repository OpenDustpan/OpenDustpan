package storetest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// testRestoreKeepsAuditName restores a backup whose audit log holds an entry of
// a service principal of a namespace. The check of the staged log reads each
// field that the hash covers, so it refuses the backup when it reads the name
// or the namespace of the subject wrong.
func testRestoreKeepsAuditName(t *testing.T, newStore RestoreFactory) {
	t.Helper()

	bot := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: now(), UpdatedAt: now(), DisabledAt: time.Time{}, ID: "prn-named", Subject: "ci-deploy",
		DisplayName: "", Kind: principal.KindService, Source: principal.SourceLocal, Namespace: "acme",
		GroupCount: 0, BreakGlass: false,
	})

	r := newStagedRestoreWith(t, newStore, func(t *testing.T, src BackupStore) {
		t.Helper()
		appendNamedEntry(t, src, bot)
	})
	area := r.stage(t, r.held.Claim.Token)

	if err := r.dst.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatalf("enter maintenance mode: %v", err)
	}

	_, err := r.staging.ApplyRestoreArea(t.Context(), r.held.Claim.Step(backup.RestoreStepSwap), area,
		backup.PlainSwap(false))
	if err != nil {
		t.Fatalf("swap: %v", err)
	}

	log, ok := r.dst.(audit.Store)
	if !ok {
		t.Fatal("the restored store keeps no audit log")
	}

	list, err := log.List(t.Context(), "acme", audit.Page{Size: 100, Before: 0})
	if err != nil {
		t.Fatalf("list the restored log: %v", err)
	}

	for i := range list.Entries {
		e := &list.Entries[i]
		if e.Subject != bot.Subject {
			continue
		}

		if e.SubjectName() != "ci-deploy" || e.SubjectNamespace() != "acme" {
			t.Errorf("restored entry = %q of %q, want ci-deploy of acme", e.SubjectName(), e.SubjectNamespace())
		}

		return
	}

	t.Fatalf("the restored log has no entry of %s", bot.Subject)
}

// appendNamedEntry stores bot in src and appends one audit entry of it. It
// skips a store that keeps no principals or no audit log.
func appendNamedEntry(t *testing.T, src BackupStore, bot principal.Principal) {
	t.Helper()

	principals, ok := src.(principal.Store)
	if !ok {
		t.Skip("the store keeps no principals")
	}

	log, ok := src.(audit.Store)
	if !ok {
		t.Skip("the store keeps no audit log")
	}

	fence := mustNamespace(t, src, bot.Namespace).Fence()

	err := principals.CreateNamespacePrincipal(t.Context(), bot, fence, gateEntry(bot.Namespace, "principal:create"))
	if err != nil {
		t.Fatalf("create the service principal: %v", err)
	}

	e := gateEntry(bot.Namespace, "unit:read")
	e.Subject = bot.Subject

	if _, err := log.Append(t.Context(), fence, e); err != nil {
		t.Fatalf("append the entry: %v", err)
	}
}
