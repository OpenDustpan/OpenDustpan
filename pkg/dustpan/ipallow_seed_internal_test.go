package dustpan

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// OpenInstallationList is an installation list that holds every address. The
// one switch turns the installation list on with the namespace lists, and an
// installation list that no address matches refuses each request. A test of a
// namespace list, or of another layer, gives the server this list, so the
// request reaches the layer that the test examines.
const OpenInstallationList = "0.0.0.0/0,::/0"

// SeedInstallationList writes the installation list straight into the
// settings store of st. It is the layer below the PATCH check, so a test can
// give a server a list before the first request.
func SeedInstallationList(tb testing.TB, st *sqlite.Store, value string) {
	tb.Helper()

	SeedInstallationSetting(tb, st, ipallow.SettingInstallation, value)
}

// SeedInstallationSetting writes one installation setting of the IP allowlist
// straight into the settings store of st, below the PATCH check.
func SeedInstallationSetting(tb testing.TB, st *sqlite.Store, key, value string) {
	tb.Helper()

	reg, err := setting.NewRegistry(ipallow.SettingDeclarations())
	if err != nil {
		tb.Fatalf("registry: %v", err)
	}

	stored, err := st.SettingStore().Load(tb.Context(), setting.InstallationScope())
	if err != nil {
		tb.Fatalf("load the settings: %v", err)
	}

	_, err = st.SettingStore().Update(
		tb.Context(), setting.InstallationScope(), namespace.Fence{Namespace: "", FailoverVersion: 0},
		setting.ChangeInput{
			Registry: reg, Static: nil,
			Patch: setting.Patch{{Key: key, Value: value, Delete: false}},
			Entry: audit.Entry{
				At: time.UnixMilli(1), Namespace: audit.ServerScope, Subject: "admin", IDPSubject: "", TokenID: "",
				Action: string(identity.ActionServerManageSettings), Object: audit.ServerScope.String(),
				Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "192.0.2.1", UserAgent: "",
				Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
				ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "", PrincipalKind: "",
				JobID: "", Origin: nil,
			},
			IfMatch: stored.Revision, Fresh: setting.FreshStepPassed, AtMs: 1_700_000_000_000,
			Guards: nil,
		},
	)
	if err != nil {
		tb.Fatalf("store the installation setting %s: %v", key, err)
	}
}
