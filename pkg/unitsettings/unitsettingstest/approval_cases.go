package unitsettingstest

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// otherRepository is a repository that settingsFor does not name.
const otherRepository = "evil/infra"

func approvalCases() []suiteCase {
	return []suiteCase{
		{name: "put with an approval stores the approved location", test: testApprovalStored},
		{name: "put replaces and clears the approved location", test: testApprovalReplaced},
		{name: "put with no approval keeps the approved location", test: testApprovalKept},
		{name: "put of an approval alone writes a version and an entry", test: testApprovalAlone},
		{name: "put of an approval of another location returns invalid", test: testApprovalOfAnotherLocation},
		{name: "put of an approval of a location that is not valid returns invalid", test: testApprovalInvalid},
		{name: "put of an approval for other attachments returns conflict", test: testApprovalOfOtherAttachments},
		{name: "delete removes the approved location", test: testApprovalDeleted},
	}
}

// approved returns s with an approval of its repository through connection, for
// the attachments.
func approved(s unitsettings.Settings, connection string, attachments ...string) *unitsettings.Settings {
	s.Approval = &unitsettings.Approval{
		Location:    unitsettings.LocationOf(connection, s.CodeLocation.Repository),
		Attachments: attachments,
	}

	return &s
}

// secondVersion is the version after two writes that changed the settings.
const secondVersion = 2

// checkApproved reads the unit and compares its approved location.
func checkApproved(t *testing.T, h Harness, unit identity.Object, want unitsettings.ApprovedLocation, version int64) {
	t.Helper()

	got, err := h.Store.Get(t.Context(), unit)
	if err != nil {
		t.Fatal(err)
	}

	if got.Approved != want || got.Version != version || got.Approval != nil {
		t.Errorf("Get = %+v at version %d with approval %v, want %+v at version %d with none",
			got.Approved, got.Version, got.Approval, want, version)
	}
}

func testApprovalStored(t *testing.T, h Harness) {
	t.Helper()

	fence, connection := h.Namespace(t, "acme"), forge.NewConnectionID()
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	want := unitsettings.LocationOf(connection, s.CodeLocation.Repository)

	if out := put(t, h, approved(s, connection), 0, fence); out.Approved != want || out.Approval != nil {
		t.Errorf("Put = %+v, %v, want %+v and no approval", out.Approved, out.Approval, want)
	}

	checkApproved(t, h, s.Unit, want, 1)
}

func testApprovalReplaced(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	put(t, h, approved(s, forge.NewConnectionID()), 0, fence)

	connection := forge.NewConnectionID()
	s.CodeLocation.Repository = otherRepository
	put(t, h, approved(s, connection), 1, fence)
	checkApproved(t, h, s.Unit, unitsettings.LocationOf(connection, otherRepository), secondVersion)

	s.CodeLocation = unitsettings.CodeLocation{Connection: "", Repository: "", Ref: "", Directory: ""}
	put(t, h, approved(s, ""), secondVersion, fence)
	checkApproved(t, h, s.Unit, unitsettings.LocationOf("", ""), secondVersion+1)
}

func testApprovalKept(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	want := unitsettings.LocationOf("", s.CodeLocation.Repository)
	put(t, h, approved(s, ""), 0, fence)

	// The caller names an approved location. The store takes it from an approval
	// only.
	s.CodeLocation.Repository = otherRepository
	s.Approved = unitsettings.LocationOf("", otherRepository)
	put(t, h, &s, 1, fence)
	checkApproved(t, h, s.Unit, want, secondVersion)

	first := settingsFor(h.Unit(t, "acme", "pulumi", "web/dev"))
	first.Approved = unitsettings.LocationOf("", otherRepository)
	put(t, h, &first, 0, fence)
	checkApproved(t, h, first.Unit, unitsettings.ApprovedLocation{Connection: "", Repository: ""}, 1)
}

func testApprovalAlone(t *testing.T, h Harness) {
	t.Helper()

	fence, connection := h.Namespace(t, "acme"), forge.NewConnectionID()
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	want := unitsettings.LocationOf(connection, s.CodeLocation.Repository)

	put(t, h, &s, 0, fence)
	put(t, h, approved(s, connection), 1, fence)
	put(t, h, approved(s, connection), secondVersion, fence)
	checkApproved(t, h, s.Unit, want, secondVersion)

	entries := h.Audit(t, "acme")
	last := entries[len(entries)-1]

	if len(last.Changes) != 1 || last.Changes[0].Key != "approvedLocation" ||
		last.Changes[0].New != want.String() {
		t.Errorf("entry = %+v, want the one change of the approved location to %q", last.Changes, want)
	}
}

func testApprovalOfAnotherLocation(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	s.CodeLocation.Connection = forge.NewConnectionID()

	repository := approved(s, s.CodeLocation.Connection)
	repository.Approval.Location.Repository = otherRepository

	for _, in := range []*unitsettings.Settings{repository, approved(s, forge.NewConnectionID()), approved(s, "")} {
		refuseApproval(t, h, in, fence, unitsettings.ErrInvalid)
	}
}

func testApprovalInvalid(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	// A connection with no form.
	refuseApproval(t, h, approved(s, "\x00; DROP"), fence, unitsettings.ErrInvalid)

	s.CodeLocation.Repository = ""
	in := approved(s, "")
	in.Approval.Location.Connection = forge.NewConnectionID()
	// A connection with no repository.
	refuseApproval(t, h, in, fence, unitsettings.ErrInvalid)
}

func testApprovalOfOtherAttachments(t *testing.T, h Harness) {
	t.Helper()

	fence, other := h.Namespace(t, "acme"), h.Namespace(t, "other")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	// An attachment that is gone.
	refuseApproval(t, h, approved(s, "", "pat-gone"), fence, unitsettings.ErrConflict)

	h.Attach(t, other, identity.NamespaceObject("other"), "foreign")
	unit := h.Attach(t, fence, s.Unit, "app")
	whole := h.Attach(t, fence, identity.NamespaceObject("acme"), "base")

	for _, held := range [][]string{nil, {unit}, {unit, unit}, {unit, whole, "pat-gone"}} {
		refuseApproval(t, h, approved(s, "", held...), fence, unitsettings.ErrConflict)
	}

	put(t, h, approved(s, "", unit, whole), 0, fence)
	checkApproved(t, h, s.Unit, unitsettings.LocationOf("", s.CodeLocation.Repository), 1)
	put(t, h, approved(s, "", whole, unit), 1, fence)
}

func testApprovalDeleted(t *testing.T, h Harness) {
	t.Helper()

	fence := h.Namespace(t, "acme")
	s := settingsFor(h.Unit(t, "acme", "pulumi", "web/prod"))
	put(t, h, approved(s, ""), 0, fence)

	if err := tryDelete(t, h, s.Unit, 1, fence); err != nil {
		t.Fatal(err)
	}

	put(t, h, &s, 0, fence)
	checkApproved(t, h, s.Unit, unitsettings.ApprovedLocation{Connection: "", Repository: ""}, 1)
}

// refuseApproval writes in as the first record, and checks the error and that the
// store kept nothing.
func refuseApproval(t *testing.T, h Harness, in *unitsettings.Settings, fence namespace.Fence, want error) {
	t.Helper()

	if err := tryPut(t, h, in, 0, fence); !errors.Is(err, want) {
		t.Errorf("Put with the approval %+v = %v, want %v", in.Approval, err, want)
	}

	if _, err := h.Store.Get(t.Context(), in.Unit); !errors.Is(err, unitsettings.ErrNotFound) {
		t.Errorf("Get after the approval %+v = %v, want ErrNotFound", in.Approval, err)
	}
}
