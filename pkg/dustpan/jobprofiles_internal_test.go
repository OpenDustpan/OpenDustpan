package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

var errRecordsDown = errors.New("records are down")

// onePrincipal is a principal store that answers record for each ID.
type onePrincipal struct {
	principal.Store

	record principal.Principal
	err    error
}

func (s onePrincipal) GetPrincipal(context.Context, string) (principal.Principal, error) {
	return s.record, s.err
}

// TestProfileAuthority proves that only a live principal of the namespace or
// of the installation can be an authority, and that it gets no more than the
// grants of its record.
func TestProfileAuthority(t *testing.T) {
	t.Parallel()

	good := func() principal.Principal {
		var p principal.Principal

		p.ID, p.Subject, p.Kind = "prn-1", "user:ada", principal.KindPerson

		return p
	}

	for name, row := range map[string]struct {
		change func(s *onePrincipal)
		want   error
	}{
		"a person":                     {func(*onePrincipal) {}, nil},
		"a principal of the namespace": {func(s *onePrincipal) { s.record.Namespace = "acme" }, nil},
		"no record": {
			func(s *onePrincipal) { s.err = principal.ErrNotFound }, profile.ErrAttachmentAuthority,
		},
		"a disabled principal": {
			func(s *onePrincipal) { s.record.DisabledAt = time.Unix(1, 0) }, profile.ErrAttachmentAuthority,
		},
		"another record": {func(s *onePrincipal) { s.record.ID = "prn-2" }, profile.ErrAttachmentAuthority},
		"a principal of another namespace": {
			func(s *onePrincipal) { s.record.Namespace = "victim" }, profile.ErrAttachmentAuthority,
		},
		"a principal of the server": {
			func(s *onePrincipal) { s.record.Subject = identity.NamespaceServicePrefix + "acme" },
			profile.ErrAttachmentAuthority,
		},
		"a failed store": {func(s *onePrincipal) { s.err = errRecordsDown }, errRecordsDown},
	} {
		records := onePrincipal{Store: nil, record: good(), err: nil}
		row.change(&records)

		got, err := profileAuthority(records)(t.Context(), "acme", "prn-1")
		if !errors.Is(err, row.want) {
			t.Errorf("%s: error = %v, want %v", name, err, row.want)
		}

		if err != nil && got.Subject != "" {
			t.Errorf("%s: principal = %+v, want none", name, got)
		}

		if err == nil && (got.Subject != "user:ada" || got.Admin || got.TemporaryAdministrator || got.JobID != "") {
			t.Errorf("%s: principal = %+v, want the plain record", name, got)
		}
	}
}

func noPools() fakePools { return fakePools{PoolStore: nil, pools: nil, err: nil} }

func TestJobProfilesCheckLocation(t *testing.T) {
	t.Parallel()

	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")
	own := plannerLocation("fcn-1", "acme/infra", "main", "web")
	conns := fakeForge{records: []forge.ConnectionRecord{forgeRecord("acme", "fcn-1", true)}, getErr: nil, listErr: nil}
	record := unitRecord("", own)
	record.Approved = unitsettings.LocationOf("fcn-1", "acme/infra")
	planner := newSettingsPlanner(noPools(), conns, record, "")
	port := jobProfiles{attachments: nil, profiles: nil, settings: &planner, gates: nil, log: nil}

	for name, row := range map[string]struct {
		loc  job.Location
		want string
	}{
		"the settings":               {own, ""},
		"another ref and directory":  {plannerLocation("fcn-1", "acme/infra", "prod", "db"), ""},
		"another repository":         {plannerLocation("fcn-1", "acme/evil", "main", "web"), "setting repository"},
		"another connection":         {plannerLocation("fcn-2", "acme/infra", "main", "web"), "setting connection"},
		"no connection":              {plannerLocation("", "acme/infra", "main", "web"), "setting connection"},
		"other letter cases":         {plannerLocation("fcn-1", "Acme/Infra", "main", "web"), "setting repository"},
		"a location with no content": {plannerLocation("", "", "", ""), "setting repository"},
	} {
		err := port.CheckLocation(t.Context(), unit, row.loc)
		if row.want == "" {
			if err != nil {
				t.Errorf("%s: CheckLocation = %v, want nil", name, err)
			}

			continue
		}

		if !errors.Is(err, job.ErrSecretsWithheld) || !strings.Contains(fmt.Sprint(err), row.want) {
			t.Errorf("%s: CheckLocation = %v, want ErrSecretsWithheld with %q", name, err, row.want)
		}
	}

	// The default connection of the namespace fills a setting with none.
	filled := unitRecord("", plannerLocation("", "acme/infra", "main", ""))
	filled.Approved = record.Approved
	byDefault := newSettingsPlanner(noPools(), conns, filled, "")
	port.settings = &byDefault

	if err := port.CheckLocation(t.Context(), unit, own); err != nil {
		t.Errorf("the default connection: CheckLocation = %v, want nil", err)
	}

	// A unit with no settings owns no location, not even an empty one.
	none := newSettingsPlanner(noPools(), conns, nil, "")
	port.settings = &none

	for _, l := range []job.Location{own, plannerLocation("fcn-1", "", "", ""), plannerLocation("", "", "", "")} {
		if err := port.CheckLocation(t.Context(), unit, l); !errors.Is(err, job.ErrSecretsWithheld) {
			t.Errorf("no settings: CheckLocation(%+v) = %v, want ErrSecretsWithheld", l, err)
		}
	}

	port.settings = nil

	if err := port.CheckLocation(t.Context(), unit, own); !errors.Is(err, job.ErrSecretsWithheld) {
		t.Errorf("no settings store: CheckLocation = %v, want ErrSecretsWithheld", err)
	}

	broken := newSettingsPlanner(noPools(), conns, nil, "")
	broken.settings = settingsFailing(nil, errRecordsDown, nil)
	port.settings = &broken

	if err := port.CheckLocation(t.Context(), unit, own); !errors.Is(err, errRecordsDown) {
		t.Errorf("a failed store: CheckLocation = %v, want the error", err)
	}
}

// TestNoJobProfilesFailsClosed proves that a server with no profile store finds
// no profile, and that it never answers one.
func TestNoJobProfilesFailsClosed(t *testing.T) {
	t.Parallel()

	var port jobProfiles

	unit := jobTestUnit(t, "acme", "web").WithUnitID("ws-1")

	if covered, err := port.HasProfiles(t.Context(), unit); err != nil || covered {
		t.Errorf("HasProfiles = %v, %v, want false", covered, err)
	}

	err := port.CheckLocation(t.Context(), unit, plannerLocation("", "", "", ""))
	if !errors.Is(err, job.ErrSecretsWithheld) {
		t.Errorf("CheckLocation = %v, want ErrSecretsWithheld", err)
	}

	if pins, err := port.FixProfiles(t.Context(), unit); err == nil || pins != nil {
		t.Errorf("FixProfiles = %v, %v, want an error", pins, err)
	}
}

// TestJobProfilesGates proves that an enforced gate at profile.open stops the
// pins of a job, before the port reads a profile.
func TestJobProfilesGates(t *testing.T) {
	t.Parallel()

	ns := gate.NamespaceScope("acme")
	live := inventoryOf(inventoryEntry("web", "ws-1"))
	unit := jobTestUnit(t, "acme", "web")

	for name, row := range map[string]struct {
		snaps *fakeSnapshots
		want  error
		text  string
	}{
		"enforced":         {snapshotsOf(testGate(ns, "ask", gate.PointProfileOpen, gate.ModeEnforce)), job.ErrGateEnforced, "ask"},
		"an unknown mode":  {snapshotsOf(testGate(ns, "odd", gate.PointProfileOpen, gate.Mode(""))), job.ErrGateEnforced, "odd"},
		"evaluate mode":    {snapshotsOf(testGate(ns, "watch", gate.PointProfileOpen, gate.ModeEvaluate)), nil, ""},
		"a gate of a save": {snapshotsOf(testGate(ns, "save", gate.PointProfileSave, gate.ModeEnforce)), nil, ""},
		"unreadable gates": {&fakeSnapshots{cfg: configOf(), err: errJobStoreDown, chains: nil}, job.ErrGateEnforced, "cannot be read"},
	} {
		port := jobProfiles{
			attachments: nil, profiles: nil, settings: nil, log: slog.New(slog.DiscardHandler),
			gates: jobGates{snapshots: row.snaps, members: inventoryFacts{reader: live, ids: nil, deleted: nil}},
		}

		err := port.refuseGates(t.Context(), unit)
		if !errors.Is(err, row.want) || (err != nil && (!strings.Contains(err.Error(), row.text) ||
			strings.Contains(err.Error(), errJobStoreDown.Error()))) {
			t.Errorf("%s: refuseGates = %v, want %v with %q", name, err, row.want, row.text)
		}
	}

	var bare profile.Service

	port := jobProfiles{
		attachments: nil,
		profiles:    &bare,
		settings:    nil,
		log:         slog.New(slog.DiscardHandler),
		gates: jobGates{
			snapshots: snapshotsOf(testGate(ns, "ask", gate.PointProfileOpen, gate.ModeEnforce)),
			members:   inventoryFacts{reader: live, ids: nil, deleted: nil},
		},
	}
	if pins, err := port.FixProfiles(t.Context(), unit); !errors.Is(err, job.ErrGateEnforced) || pins != nil {
		t.Errorf("FixProfiles = %v, %v, want ErrGateEnforced", pins, err)
	}

	port.gates = nil
	if _, err := port.FixProfiles(t.Context(), unit); !errors.Is(err, ErrMissingOption) {
		t.Errorf("FixProfiles with no gates = %v, want ErrMissingOption", err)
	}
}

// TestJobProfilesReadTheSettingsOfTheServer proves that the profile port of a
// server compares the location of a job with the settings that the server keeps.
func TestJobProfilesReadTheSettingsOfTheServer(t *testing.T) {
	t.Parallel()

	var svc services

	w := newEditWorld(t, "")
	w.cfg.profiles.store = struct{ profile.Store }{Store: nil}
	w.cfg.profiles.service = new(profile.Service)

	port, err := newJobProfiles(svc, w.cfg, jobGates{snapshots: nil, members: nil})
	if err != nil {
		t.Fatal(err)
	}

	own := plannerLocation(w.conn, abandonRepo, "main", "")
	if err := port.CheckLocation(t.Context(), w.unit, own); !errors.Is(err, job.ErrSecretsWithheld) {
		t.Errorf("CheckLocation with no approval = %v, want ErrSecretsWithheld", err)
	}

	approveLocation(t, w)

	if err := port.CheckLocation(t.Context(), w.unit, own); err != nil {
		t.Errorf("CheckLocation of the settings = %v, want nil", err)
	}

	other := plannerLocation(w.conn, "acme/evil", "main", "")
	if err := port.CheckLocation(t.Context(), w.unit, other); !errors.Is(err, job.ErrSecretsWithheld) {
		t.Errorf("CheckLocation of another repository = %v, want ErrSecretsWithheld", err)
	}
}

// approveLocation saves the settings of the unit of w again, with an approval of their
// code location.
func approveLocation(t *testing.T, w *abandonWorld) {
	t.Helper()

	stored, err := w.cfg.unitSettingsStore.Get(t.Context(), w.unit)
	if err != nil {
		t.Fatal(err)
	}

	stored.Approval = &unitsettings.Approval{
		Location: unitsettings.LocationOf(w.conn, abandonRepo), Attachments: nil,
	}

	entry := abandonEntry("acme", "test", w.unit.String())
	if _, err = w.cfg.unitSettingsStore.Put(t.Context(), &stored, stored.Version, w.fence, entry); err != nil {
		t.Fatal(err)
	}
}
