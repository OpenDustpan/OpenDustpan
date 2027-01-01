package sqlite_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/outputshare/outputsharetest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// openOutputShare returns a fresh store and the path of its database.
func openOutputShare(t *testing.T) (*sqlite.Store, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")

	copyTemplate(t, path)

	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	return s, path
}

// outputShareHarness returns the harness of the output sharing suite over a
// fresh store. The store serves the setting and no rule yet.
func outputShareHarness(t *testing.T) outputsharetest.Harness {
	t.Helper()

	s, path := openOutputShare(t)

	h := outputsharetest.Harness{
		Store:        s.OutputSharingStore(),
		Records:      s.Idempotency(idempotencytest.TestWrapper(t, 1)),
		Checker:      nil,
		Attachments:  nil,
		States:       nil,
		Outputs:      nil,
		SaveOutputs:  nil,
		DeleteUnit:   nil,
		DeleteOnRead: nil,
		RemoveUnit:   nil, PurgeUnit: nil, RenameUnit: nil, MoveUnit: nil, RemakeCollection: nil,
		Settings: s.OutputSharing(),
		Namespace: func(t *testing.T, name string) namespace.Fence {
			t.Helper()

			return ensureNamespace(t, s, namespace.Name(name))
		},
		Unit:      nil,
		UnitFault: nil,
		Authority: nil,
		Profile:   nil,
		Attach:    nil,
		SaveState: nil,
		Grant:     nil,
		Job:       nil,
		Disable:   nil,
		Audited: func(t *testing.T, ns string) []string {
			t.Helper()

			entries := allAuditEntries(t, s, namespace.Name(ns))
			actions := make([]string, 0, len(entries))

			for i := range entries {
				actions = append(actions, entries[i].Action)
			}

			return actions
		},
		AuditEntries: func(t *testing.T, ns string) []audit.Entry {
			t.Helper()

			return allAuditEntries(t, s, namespace.Name(ns))
		},
		Calls: nil,
		StoreRaw: func(t *testing.T, r outputshare.Rule) {
			t.Helper()

			plantRuleRow(t, path, r)
		},
		StoreRawOutput: func(t *testing.T, ns namespace.Name, id outputshare.ID, name string, secret bool) {
			t.Helper()

			plantRuleOutput(t, path, []any{ns.String(), string(id), name, secret})
		},
		SettingRaw: func(t *testing.T, ns namespace.Name, value string) {
			t.Helper()

			plantSettingRow(t, path, ns, value)
		},
	}

	h = outputsharetest.WithUnits(h, s)

	return outputsharetest.WithUnitFault(h, s, func(t *testing.T) func() {
		t.Helper()

		return armAuditFault(t, path)
	})
}

// armAuditFault makes each insert of an audit entry fail, as a fault after the
// write of the first rule of a new unit and before the commit. The function
// that it returns removes the fault.
func armAuditFault(t *testing.T, path string) func() {
	t.Helper()

	conn := rawSettingDB(t, path)

	const arm = `CREATE TRIGGER inject_audit_fault BEFORE INSERT ON audit_entries
		BEGIN SELECT RAISE(ABORT, 'injected fault'); END`

	if _, err := conn.ExecContext(t.Context(), arm); err != nil {
		t.Fatalf("arm the audit fault: %v", err)
	}

	return func() {
		ctx := context.WithoutCancel(t.Context())

		if _, err := conn.ExecContext(ctx, `DROP TRIGGER inject_audit_fault`); err != nil {
			t.Errorf("remove the audit fault: %v", err)
		}
	}
}

// plantRuleRow writes the rule r as a row with direct SQL and the CHECK
// constraints off, as a row of another version could hold it.
func plantRuleRow(t *testing.T, path string, r outputshare.Rule) {
	t.Helper()

	conn := rawSettingDB(t, path)

	if _, err := conn.ExecContext(t.Context(), `PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatalf("ignore check constraints: %v", err)
	}

	insert := outputsharetest.RawRuleInsertSQLite()

	if _, err := conn.ExecContext(t.Context(), insert, outputsharetest.RawRuleRow(r)...); err != nil {
		t.Fatalf("plant the sharing rule %q: %v", r.ID, err)
	}
}

// plantRuleOutput writes one output of a rule with direct SQL and the CHECK
// constraints off: its namespace, the rule ID, the name and the secret mark.
func plantRuleOutput(t *testing.T, path string, row []any) {
	t.Helper()

	conn := rawSettingDB(t, path)

	if _, err := conn.ExecContext(t.Context(), `PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatalf("ignore check constraints: %v", err)
	}

	if _, err := conn.ExecContext(t.Context(), outputsharetest.RawOutputInsertSQLite(), row...); err != nil {
		t.Fatalf("plant the output of a sharing rule: %v", err)
	}
}

// rawSettingDB opens the database at path with direct SQL, on one
// connection, because a pragma holds for one connection only.
func rawSettingDB(t *testing.T, path string) *sql.DB {
	t.Helper()

	conn, err := openRawDB(path)
	if err != nil {
		t.Fatalf("open raw database: %v", err)
	}

	conn.SetMaxOpenConns(1)

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close raw database: %v", closeErr)
		}
	})

	return conn
}

// storeSettingRow writes value as the output sharing setting of ns with direct
// SQL, with the CHECK of the column on, and returns the error of the write.
func storeSettingRow(t *testing.T, path string, ns namespace.Name, value string) error {
	t.Helper()

	_, err := rawSettingDB(t, path).ExecContext(t.Context(),
		`UPDATE namespaces SET output_sharing_default = ? WHERE name = ?`, value, ns.String())
	if err != nil {
		return fmt.Errorf("update the output sharing setting: %w", err)
	}

	return nil
}

// plantSettingRow writes value as the output sharing setting of ns with direct
// SQL and the CHECK constraints off, as a row of another version could hold
// such a value.
func plantSettingRow(t *testing.T, path string, ns namespace.Name, value string) {
	t.Helper()

	conn := rawSettingDB(t, path)

	if _, err := conn.ExecContext(t.Context(), `PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatalf("ignore check constraints: %v", err)
	}

	_, err := conn.ExecContext(t.Context(),
		`UPDATE namespaces SET output_sharing_default = ? WHERE name = ?`, value, ns.String())
	if err != nil {
		t.Fatalf("plant the output sharing setting %q: %v", value, err)
	}
}

func TestOutputShareConformance(t *testing.T) {
	t.Parallel()

	outputsharetest.Run(t, outputShareHarness)
}

// TestOutputSharingDefaultColumnRefusesAnotherValue proves the layer of the
// table alone: the CHECK of the column refuses a value that is not a value of
// the setting, also when the store code is skipped.
func TestOutputSharingDefaultColumnRefusesAnotherValue(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	ensureNamespace(t, s, "acme")

	for _, bad := range []string{"", "everyone", "Nobody", "namespace "} {
		err := storeSettingRow(t, path, "acme", bad)
		if err == nil || !strings.Contains(err.Error(), "CHECK") {
			t.Fatalf("store the setting %q = %v, want the refusal of the CHECK of the column", bad, err)
		}
	}

	for _, good := range []string{"namespace", "nobody"} {
		if err := storeSettingRow(t, path, "acme", good); err != nil {
			t.Fatalf("store the setting %q: %v", good, err)
		}
	}
}

// settingOld returns the Old value of the one change of each entry of ns, or
// "-" for an entry with no Old value, oldest first.
func settingOld(entries []audit.Entry) []string {
	out := make([]string, 0, len(entries))

	for i := range entries {
		old := "-"
		if len(entries[i].Changes) == 1 && entries[i].Changes[0].Old != nil {
			old = *entries[i].Changes[0].Old
		}

		out = append(out, old)
	}

	return out
}

// TestSettingFenceCheckAlone proves the comparison that SetSetting makes
// before the transaction, with no store behind it: a fence of another
// namespace is refused, and a fence of the namespace passes.
func TestSettingFenceCheckAlone(t *testing.T) {
	t.Parallel()

	for _, bad := range []namespace.Fence{
		{Namespace: "globex", FailoverVersion: 1},
		{Namespace: "", FailoverVersion: 1},
		{Namespace: "acme ", FailoverVersion: 1},
		{Namespace: "ACME", FailoverVersion: 1},
	} {
		if err := sqlite.CheckSettingFence("acme", bad); !errors.Is(err, namespace.ErrFenced) {
			t.Fatalf("CheckSettingFence(acme, %+v) = %v, want namespace.ErrFenced", bad, err)
		}
	}

	if err := sqlite.CheckSettingFence("acme", namespace.Fence{Namespace: "acme", FailoverVersion: 1}); err != nil {
		t.Fatalf("CheckSettingFence with the fence of the namespace: %v", err)
	}
}

// TestSettingTransactionRefusesAForeignFence proves the layer inside the
// transaction alone. It skips the pre-check of SetSetting and gives the
// setting of acme a valid fence and a valid entry of globex. The fence check
// of the transaction accepts both, so only the comparison inside the
// transaction stops the write.
func TestSettingTransactionRefusesAForeignFence(t *testing.T) {
	t.Parallel()

	s, _ := openOutputShare(t)
	acme := ensureNamespace(t, s, "acme")
	globex := ensureNamespace(t, s, "globex")
	ctx := t.Context()

	beforeAcme, beforeGlobex := len(allAuditEntries(t, s, "acme")), len(allAuditEntries(t, s, "globex"))

	err := sqlite.WriteSettingInTx(ctx, s, sqlite.SettingWrite{
		Namespace: "acme", Value: outputshare.DefaultNamespace, Fence: globex,
		Entry: outputsharetest.EntryForSetting(globex, outputshare.DefaultNamespace),
	})
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("write under the fence of globex = %v, want namespace.ErrFenced", err)
	}

	for _, ns := range []namespace.Name{"acme", "globex"} {
		got, getErr := s.OutputSharing().Setting(ctx, ns)
		if getErr != nil || got != outputshare.DefaultNobody {
			t.Fatalf("Setting(%s) = %q, %v, want nobody and no error", ns, got, getErr)
		}
	}

	if n := len(allAuditEntries(t, s, "acme")); n != beforeAcme {
		t.Fatalf("the refused write added %d entries in acme", n-beforeAcme)
	}

	if n := len(allAuditEntries(t, s, "globex")); n != beforeGlobex {
		t.Fatalf("the refused write added %d entries in globex", n-beforeGlobex)
	}

	own := sqlite.SettingWrite{
		Namespace: "acme", Value: outputshare.DefaultNamespace, Fence: acme,
		Entry: outputsharetest.EntryForSetting(acme, outputshare.DefaultNamespace),
	}

	if err := sqlite.WriteSettingInTx(ctx, s, own); err != nil {
		t.Fatalf("write under the fence of acme: %v", err)
	}
}

// TestSettingAuditOldValueIsReadInTheTransaction proves that the store sets
// the Old value of the change to the value that the write replaced, whatever
// Old the caller gave, and that it does not change the entry of the caller.
func TestSettingAuditOldValueIsReadInTheTransaction(t *testing.T) {
	t.Parallel()

	s, _ := openOutputShare(t)
	fence := ensureNamespace(t, s, "acme")
	ctx := t.Context()
	lie := "namespace"

	first := outputsharetest.EntryForSetting(fence, outputshare.DefaultNamespace)
	first.Changes[0].Old = &lie

	settings := s.OutputSharing()

	err := settings.SetSetting(ctx, "acme", outputshare.DefaultNamespace, fence, first)
	if err != nil {
		t.Fatalf("first SetSetting: %v", err)
	}

	if first.Changes[0].Old != &lie || lie != "namespace" {
		t.Fatal("SetSetting changed the changes of the entry of the caller")
	}

	second := outputsharetest.EntryForSetting(fence, outputshare.DefaultNobody)

	err = settings.SetSetting(ctx, "acme", outputshare.DefaultNobody, fence, second)
	if err != nil {
		t.Fatalf("second SetSetting: %v", err)
	}

	if second.Changes[0].Old != nil {
		t.Fatal("SetSetting changed the changes of the entry of the caller")
	}

	got := settingOld(allAuditEntries(t, s, "acme"))
	if want := []string{"nobody", "namespace"}; !slices.Equal(got, want) {
		t.Fatalf("Old values of the entries = %q, want %q", got, want)
	}
}

// TestSettingPreCheckRefusesAForeignFenceAlone proves the pre-check call of
// SetSetting alone. A canceled context makes every transaction fail, so only
// the pre-check can answer namespace.ErrFenced for a fence of another
// namespace.
func TestSettingPreCheckRefusesAForeignFenceAlone(t *testing.T) {
	t.Parallel()

	s, _ := openOutputShare(t)
	globex := ensureNamespace(t, s, "globex")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := s.OutputSharing().SetSetting(ctx, "acme", outputshare.DefaultNamespace, globex,
		outputsharetest.EntryForSetting(globex, outputshare.DefaultNamespace))
	if !errors.Is(err, namespace.ErrFenced) {
		t.Fatalf("SetSetting under the fence of globex with a canceled context = %v, want namespace.ErrFenced", err)
	}
}

// TestSettingRepairsAnInvalidStoredValue proves that a valid change replaces
// a stored value that fails Validate, that the audit change records the raw
// value marked invalid, and that a read of the invalid value still fails
// closed.
func TestSettingRepairsAnInvalidStoredValue(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	fence := ensureNamespace(t, s, "acme")
	ctx := t.Context()
	settings := s.OutputSharing()

	plantSettingRow(t, path, "acme", "every one")

	if got, err := settings.Setting(ctx, "acme"); !errors.Is(err, outputshare.ErrInvalid) || got != "" {
		t.Fatalf("Setting of the invalid value = %q, %v, want ErrInvalid and no value", got, err)
	}

	err := settings.SetSetting(ctx, "acme", outputshare.DefaultNamespace, fence,
		outputsharetest.EntryForSetting(fence, outputshare.DefaultNamespace))
	if err != nil {
		t.Fatalf("SetSetting over the invalid value: %v", err)
	}

	if got, err := settings.Setting(ctx, "acme"); err != nil || got != outputshare.DefaultNamespace {
		t.Fatalf("Setting after the repair = %q, %v, want namespace", got, err)
	}

	got := settingOld(allAuditEntries(t, s, "acme"))
	if want := []string{"invalid:\"every one\""}; !slices.Equal(got, want) {
		t.Fatalf("Old values of the entries = %q, want %q", got, want)
	}
}

// TestOutputSharingSettingSurvivesABackupRestore proves that a restore brings
// back the value namespace of the setting, and not the value that the
// namespace holds at the restore.
func TestOutputSharingSettingSurvivesABackupRestore(t *testing.T) {
	t.Parallel()

	st, ok := openBackup(t).(*backupStore)
	if !ok {
		t.Fatal("the backup store is not a *backupStore")
	}

	ps, ok := storetest.BackupStore(st).(storetest.PortableRestoreStore)
	if !ok {
		t.Fatal("the SQLite store does not export and stage the portable format")
	}

	ctx := t.Context()
	fence := ensureNamespace(t, st.Store, "acme")
	settings := st.OutputSharing()

	err := settings.SetSetting(
		ctx,
		"acme",
		outputshare.DefaultNamespace,
		fence,
		outputsharetest.EntryForSetting(fence, outputshare.DefaultNamespace),
	)
	if err != nil {
		t.Fatalf("set namespace: %v", err)
	}

	outputsharetest.PutBackupRule(t, st.OutputSharing(), fence)

	files, sum, descs := storetest.PortableFiles(t, ps)

	outputsharetest.ChangeBackupRule(t, st.OutputSharing(), fence)

	err = settings.SetSetting(
		ctx,
		"acme",
		outputshare.DefaultNobody,
		fence,
		outputsharetest.EntryForSetting(fence, outputshare.DefaultNobody),
	)
	if err != nil {
		t.Fatalf("set nobody: %v", err)
	}

	_, err = ps.StagePortable(ctx, storetest.PortableOpener(files), backup.WantOf(sum), descs, storetest.StageAs(t, ps))
	if err != nil {
		t.Fatalf("stage the portable backup: %v", err)
	}

	t.Cleanup(func() {
		if discardErr := ps.DiscardStaging(context.WithoutCancel(ctx)); discardErr != nil {
			t.Errorf("discard staging: %v", discardErr)
		}
	})

	err = ps.ApplyStaging(ctx)
	if err != nil {
		t.Fatalf("apply the staged backup: %v", err)
	}

	got, err := settings.Setting(ctx, "acme")
	if err != nil || got != outputshare.DefaultNamespace {
		t.Fatalf("Setting after the restore = %q, %v, want namespace", got, err)
	}

	outputsharetest.CheckBackupRule(t, st.OutputSharing(), fence)
}

// TestSharingRuleTableRefusesAnotherKind proves the layer of the table alone:
// the CHECK constraints refuse a rule that names a principal, a whole other
// namespace, an object with no stable ID or a namespace consumer with an ID,
// also when the store code is skipped.
func TestSharingRuleTableRefusesAnotherKind(t *testing.T) {
	t.Parallel()

	for _, tc := range outputsharetest.HostileRuleRows() {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()

			s, path := openOutputShare(t)
			ensureNamespace(t, s, "acme")

			_, err := rawSettingDB(t, path).ExecContext(t.Context(), outputsharetest.RawRuleInsertSQLite(),
				tc.Row[0], tc.Row[1], tc.Row[2], tc.Row[3], tc.Row[4], tc.Row[5], tc.Row[6], tc.Row[7],
				int64(1), true, int64(1))

			switch {
			case tc.OK && err != nil:
				t.Fatalf("insert %s: %v", tc.Name, err)
			case !tc.OK && (err == nil || !strings.Contains(err.Error(), "CHECK")):
				t.Fatalf("insert %s = %v, want the refusal of a CHECK", tc.Name, err)
			default:
				// The row is accepted or refused as the case says.
			}
		})
	}
}

// TestSharingRuleOutputTableRefusesHostileRows proves the layer of the table
// alone: the constraints refuse a bad name, a name that the rule has and a rule
// that does not exist, also when the store code is skipped.
func TestSharingRuleOutputTableRefusesHostileRows(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	outputsharetest.RuleWithOutput(t, s.OutputSharing(), ensureNamespace(t, s, "acme"))

	raw := rawSettingDB(t, path)

	outputsharetest.RefuseHostileOutputs(t, func(rule, output string) error {
		_, err := raw.ExecContext(t.Context(), outputsharetest.RawOutputInsertSQLite(), "acme", rule, output, true)
		if err != nil {
			return fmt.Errorf("insert the output: %w", err)
		}

		return nil
	})
}

// TestSharingRuleTablesRefuseHostileValues proves the constraints on the version
// and on the marks alone, with no store code.
func TestSharingRuleTablesRefuseHostileValues(t *testing.T) {
	t.Parallel()

	s, path := openOutputShare(t)
	outputsharetest.RuleWithOutput(t, s.OutputSharingStore(), ensureNamespace(t, s, "acme"))

	raw := rawSettingDB(t, path)

	for _, statement := range outputsharetest.HostileRuleUpdates() {
		if _, err := raw.ExecContext(t.Context(), statement); err == nil {
			t.Errorf("the table accepted %q", statement)
		}
	}
}
