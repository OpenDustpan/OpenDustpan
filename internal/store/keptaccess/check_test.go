package keptaccess_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/keptaccess"
	"opendustpan.org/opendustpan/pkg/backup"
)

// row is one row of a fake table, by column. A column that is absent is NULL.
type row map[string]string

// side is a fake of one side of a restore: the rows of each table.
type side map[string][]row

// read implements keptaccess.Read over the rows of s.
func (s side) read(_ context.Context, q keptaccess.Query) ([][]*string, error) {
	var out [][]*string

	for _, r := range s[q.Table] {
		if q.Table == backup.TablePreviewExemptions && r["revoked_at_ms"] != "0" {
			continue
		}
		if _, ended := r[q.Unset]; ended && q.Unset != "" {
			continue
		}

		values := make([]*string, len(q.Columns))

		for i, column := range q.Columns {
			if value, ok := r[column]; ok {
				values[i] = &value
			}
		}

		out = append(out, values)
	}

	return out, nil
}

// grantRow returns a current grant on object that matches target.
func grantRow(ns, object, target string) row {
	return row{"id": "grt-1", "namespace": ns, "object": object, "target": target}
}

// world returns a side that holds acme with the ID acmeID, and one unit, one
// collection and one profile of it.
func world(acmeID string) side {
	return side{
		"namespaces":  {{"id": acmeID, "name": "acme"}, {"id": "ns-beta", "name": "beta"}},
		"stacks":      {{"id": "u1", "namespace": "acme"}, {"id": "u2", "namespace": "beta"}},
		"workspaces":  {{"id": "w1", "namespace": "acme"}},
		"collections": {{"id": "col-1", "namespace": "acme"}},
		"profiles":    {{"id": "prf-1", "namespace_id": acmeID}},
	}
}

// TestCheckRefusesAnotherEntity sends hostile rows straight to the check, with
// no foreign key and no store behind it. Each refused case fails when the
// check compares a name, or when the part for its column is removed.
func TestCheckRefusesAnotherEntity(t *testing.T) {
	t.Parallel()

	const same, other = "ns-same", "ns-other"

	onAcme := grantRow("acme", "acme", "acme")
	revoked := grantRow("acme", "acme", "acme")
	revoked["revoked_at_ms"] = "5"

	cases := []struct {
		name  string
		table string
		row   row
		// staged is the ID of acme in the backup.
		staged string
		// want is a part of the refusal, or "" for no refusal.
		want string
	}{
		{name: "grant, same ID", table: "grants", row: onAcme, staged: same, want: ""},
		{
			name: "grant, other ID", table: "grants",
			row: onAcme, staged: other, want: `"ns-same" and has the ID "ns-other"`,
		},
		{name: "revoked grant, other ID", table: "grants", row: revoked, staged: other, want: ""},
		{
			name: "grant on the installation", table: "grants",
			row: grantRow("", "@server", "@server"), staged: other, want: "",
		},
		{
			name: "grant on a principal", table: "grants",
			row: grantRow("", "principal:prn-1", "principal:prn-1"), staged: other, want: "",
		},
		{
			name: "grant on a namespace that neither side holds", table: "grants",
			row: grantRow("gone", "gone", "gone"), staged: same, want: `"gone" has no live ID and is not in the backup`,
		},
		{
			name: "grant with an empty namespace column", table: "grants",
			row: grantRow("", "acme", "acme"), staged: other, want: "names two namespaces",
		},
		{
			name: "grant whose target is another namespace", table: "grants",
			row: grantRow("beta", "beta", "acme"), staged: other, want: "a target that is not its object",
		},
		{
			name: "grant with an object that does not parse", table: "grants",
			row: grantRow("acme", "a b", "a b"), staged: same, want: "an object that the server cannot read",
		},
		{
			name: "grant on a stack", table: "grants",
			row: grantRow("acme", "pulumi:acme/web/prod", "unit:u1"), staged: same, want: "",
		},
		{
			name: "grant on a workspace", table: "grants",
			row: grantRow("acme", "opentofu:acme/net", "unit:w1"), staged: same, want: "",
		},
		{
			name: "grant on a missing unit", table: "grants",
			row: grantRow("acme", "pulumi:acme/web/prod", "unit:u9"), staged: same, want: `"unit:u9"`,
		},
		{
			name: "grant on a unit of another namespace", table: "grants",
			row: grantRow("acme", "pulumi:acme/web/prod", "unit:u2"), staged: same, want: `"unit:u2"`,
		},
		{
			name: "grant on a unit, other ID", table: "grants",
			row:    grantRow("acme", "pulumi:acme/web/prod", "unit:u1"),
			staged: other, want: `"ns-other"`,
		},
		{
			name: "grant on a collection", table: "grants",
			row: grantRow("acme", "acme/prod", "collection:col-1"), staged: same, want: "",
		},
		{
			name: "grant on a stack with a name as target", table: "grants",
			row:    grantRow("acme", "pulumi:acme/web/prod", "pulumi:acme/web/prod"),
			staged: same, want: "a target that is not its object",
		},
		{
			name: "grant on a collection with a name as target", table: "grants",
			row: grantRow("acme", "acme/prod", "acme/prod"), staged: same, want: "a target that is not its object",
		},
		{
			name: "grant on a deleted collection", table: "grants",
			row: grantRow("acme", "acme/prod", "collection:col-9"), staged: same, want: "",
		},
		{
			name: "grant on a collection of another namespace", table: "grants",
			row: grantRow("beta", "beta/prod", "collection:col-1"), staged: same, want: `"collection:col-1"`,
		},
		{
			name: "grant on a profile", table: "grants",
			row: grantRow("acme", "profile/acme/prf-1", "profile/acme/prf-1"), staged: same, want: "",
		},
		{
			name: "grant on a profile folder, other ID", table: "grants",
			row:    grantRow("acme", "profile-folder/acme/net", "profile-folder/acme/net"),
			staged: other, want: `"ns-other"`,
		},
		{name: "trust rule, same ID", table: "trust_rules", row: row{"namespace": "acme"}, staged: same, want: ""},
		{
			name: "trust rule, other ID", table: "trust_rules",
			row: row{"namespace": "acme"}, staged: other, want: `"ns-other"`,
		},
		{
			name: "trust bundle, other ID", table: "trust_bundles",
			row: row{"namespace": "acme"}, staged: other, want: `"ns-other"`,
		},
		{name: "principal of the installation", table: "principals", row: row{}, staged: other, want: ""},
		{name: "principal, same ID", table: "principals", row: row{"namespace_id": same}, staged: same, want: ""},
		{
			name: "principal, other ID", table: "principals",
			row: row{"namespace_id": same}, staged: other, want: `"ns-other"`,
		},
		{
			name: "deleted principal, other ID", table: "principals",
			row: row{"namespace_id": same, "deleted_at_ms": "5"}, staged: other, want: `"ns-other"`,
		},
		{
			name: "principal with a name as ID", table: "principals",
			row: row{"namespace_id": "acme"}, staged: same, want: `"acme"`,
		},
		{
			name: "principal with an empty ID", table: "principals",
			row: row{"namespace_id": ""}, staged: same, want: "namespace",
		},
		{
			name: "Git host installation, other ID", table: "git_host_installations",
			row: row{"namespace_id": same}, staged: other, want: `"ns-other"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			live := world(same)
			live[tc.table] = append(live[tc.table], tc.row)

			err := keptaccess.Check(t.Context(), keptaccess.Sides{Live: live.read, Staged: world(tc.staged).read})
			if tc.want == "" {
				if err != nil {
					t.Fatalf("check = %v, want nil", err)
				}

				return
			}

			if err == nil || !errors.Is(err, backup.ErrRestoreAccessMismatch) ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("check = %v, want ErrRestoreAccessMismatch with %q", err, tc.want)
			}
		})
	}
}

// TestCheckRefusesALiveOnlyObject proves that a grant on a collection and on a
// profile that only the live data holds refuses.
func TestCheckRefusesALiveOnlyObject(t *testing.T) {
	t.Parallel()

	for table, g := range map[string]row{
		"collections": grantRow("acme", "acme/prod", "collection:col-1"),
		"profiles":    grantRow("acme", "profile/acme/prf-1", "profile/acme/prf-1"),
	} {
		live, staged := world("ns-same"), world("ns-same")
		live["grants"] = []row{g}
		staged[table] = nil

		err := keptaccess.Check(t.Context(), keptaccess.Sides{Live: live.read, Staged: staged.read})
		if !errors.Is(err, backup.ErrRestoreAccessMismatch) {
			t.Errorf("%s only in the live data: check = %v, want ErrRestoreAccessMismatch", table, err)
		}
	}
}

// TestCheckNamesEachMismatchInOrder proves that one refusal names every
// namespace one time, in the order of the names.
func TestCheckNamesEachMismatchInOrder(t *testing.T) {
	t.Parallel()

	live := world("ns-same")
	live["grants"] = []row{grantRow("beta", "beta", "beta"), grantRow("acme", "acme", "acme")}
	live["trust_rules"] = []row{{"namespace": "acme"}}
	staged := side{"namespaces": {{"id": "ns-old", "name": "acme"}}}

	err := keptaccess.Check(t.Context(), keptaccess.Sides{Live: live.read, Staged: staged.read})

	mismatch, ok := errors.AsType[*backup.AccessMismatchError](err)
	if !ok {
		t.Fatalf("check = %v, want an AccessMismatchError", err)
	}

	want := []backup.NamespaceMismatchError{
		{Name: "acme", LiveID: "ns-same", BackupID: "ns-old"},
		{Name: "beta", LiveID: "ns-beta", BackupID: ""},
	}
	if !slices.Equal(mismatch.Namespaces, want) {
		t.Fatalf("namespaces = %+v, want %+v", mismatch.Namespaces, want)
	}
}

// TestCheckFailsClosedOnARead proves that a read that fails on either side, and
// a row with another number of values, never pass.
func TestCheckFailsClosedOnARead(t *testing.T) {
	t.Parallel()

	failed := func(context.Context, keptaccess.Query) ([][]*string, error) { return nil, backup.ErrExportRead }
	short := func(context.Context, keptaccess.Query) ([][]*string, error) { return [][]*string{{}}, nil }
	good := world("ns-same").read

	for name, sides := range map[string]keptaccess.Sides{
		"live fails":   {Live: failed, Staged: good},
		"staged fails": {Live: good, Staged: failed},
		"live short":   {Live: short, Staged: good},
		"staged short": {Live: good, Staged: short},
	} {
		if err := keptaccess.Check(t.Context(), sides); !errors.Is(err, backup.ErrExportRead) {
			t.Errorf("%s: check = %v, want ErrExportRead", name, err)
		}
	}
}

// TestCheckRefusesAnEmptyIDOfTheBackup proves that a principal with an empty
// namespace ID refuses, also when a damaged backup holds a namespace with an
// empty ID.
func TestCheckRefusesAnEmptyIDOfTheBackup(t *testing.T) {
	t.Parallel()

	live, staged := world("ns-same"), world("ns-same")
	live["principals"] = []row{{"namespace_id": ""}}
	staged["namespaces"] = append(staged["namespaces"], row{"id": "", "name": "empty"})

	err := keptaccess.Check(t.Context(), keptaccess.Sides{Live: live.read, Staged: staged.read})
	if !errors.Is(err, backup.ErrRestoreAccessMismatch) {
		t.Fatalf("check = %v, want ErrRestoreAccessMismatch", err)
	}
}

// TestCheckRefusesOneIDOfTwoUnits proves that a damaged backup cannot give a
// stack of one namespace the ID of a workspace of another one.
func TestCheckRefusesOneIDOfTwoUnits(t *testing.T) {
	t.Parallel()

	live, staged := world("ns-same"), world("ns-same")
	live["grants"] = []row{grantRow("acme", "pulumi:acme/web/prod", "unit:u2")}
	staged["workspaces"] = append(staged["workspaces"], row{"id": "u2", "namespace": "acme"})

	err := keptaccess.Check(t.Context(), keptaccess.Sides{Live: live.read, Staged: staged.read})
	if !errors.Is(err, backup.ErrCorrupt) {
		t.Fatalf("check = %v, want ErrCorrupt", err)
	}
}

// TestCheckReadsNoLiveUnits proves that the check does not read the units of
// the live data, which can be very many.
func TestCheckReadsNoLiveUnits(t *testing.T) {
	t.Parallel()

	live := func(ctx context.Context, q keptaccess.Query) ([][]*string, error) {
		if q.Table == "stacks" || q.Table == "workspaces" {
			t.Errorf("the check reads the live table %s", q.Table)
		}

		return world("ns-same").read(ctx, q)
	}

	if err := keptaccess.Check(t.Context(), keptaccess.Sides{Live: live, Staged: world("ns-same").read}); err != nil {
		t.Fatalf("check = %v, want nil", err)
	}
}

func TestPreviewExemptionRestore(t *testing.T) {
	t.Parallel()
	live, staged := world("ns-a"), world("ns-a")
	target := row{"namespace_id": "ns-a", "unit_id": "w1", "revoked_at_ms": "0"}
	live[backup.TablePreviewExemptions] = []row{target}
	check := func() error {
		return keptaccess.Check(t.Context(), keptaccess.Sides{Live: live.read, Staged: staged.read})
	}
	if check() != nil {
		t.Fatal("same unit refused")
	}
	for _, id := range []string{"u2", "missingCanary"} {
		target["unit_id"] = id
		if err := check(); !errors.Is(err, backup.ErrRestoreAccessMismatch) || strings.Contains(err.Error(), "Canary") {
			t.Fatal("wrong mismatch")
		}
	}
	target["revoked_at_ms"] = "1"
	if check() != nil {
		t.Fatal("revocation blocked restore")
	}
}
