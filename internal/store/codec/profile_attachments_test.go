package codec_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

func unitRow() codec.ProfileAttachmentRow {
	return codec.ProfileAttachmentRow{
		ID: "pat-1", ProfileID: "prf-1", ObjectKind: "unit", ObjectID: "ws-1", Tag: "latest", Position: 1,
		AuthorityID: "prn-1", CreatedBy: "alice", CreatedAtMs: 1000, Version: 3,
		UnitTool: "opentofu", UnitName: "network", CollectionName: "",
	}
}

// TestProfileAttachmentFromRowHostile sends each damaged row to the decoder,
// with no table in front. The error names the ID and the version, so that a
// person can detach the row.
func TestProfileAttachmentFromRowHostile(t *testing.T) {
	t.Parallel()

	if _, err := codec.ProfileAttachmentFromRow("acme", unitRow()); err != nil {
		t.Fatalf("the valid row: %v", err)
	}

	for name, change := range map[string]func(r *codec.ProfileAttachmentRow){
		"a unit with no name":       func(r *codec.ProfileAttachmentRow) { r.UnitTool, r.UnitName = "", "" },
		"a unit of an unknown tool": func(r *codec.ProfileAttachmentRow) { r.UnitTool = "helm\n" },
		"a collection with no name": func(r *codec.ProfileAttachmentRow) { r.ObjectKind = "collection" },
		"an unknown kind":           func(r *codec.ProfileAttachmentRow) { r.ObjectKind = "server" },
		"no authority":              func(r *codec.ProfileAttachmentRow) { r.AuthorityID = "" },
		"a hostile tag":             func(r *codec.ProfileAttachmentRow) { r.Tag = "a\nb" },
		"position 0":                func(r *codec.ProfileAttachmentRow) { r.Position = 0 },
	} {
		r := unitRow()
		change(&r)

		_, err := codec.ProfileAttachmentFromRow("acme", r)
		if !errors.Is(err, profile.ErrInvalid) || !strings.Contains(err.Error(), `"pat-1", version 3`) {
			t.Errorf("%s: error = %v, want ErrInvalid with the ID and the version", name, err)
		}
	}
}

func TestProfileAttachmentsFromRowsRepeated(t *testing.T) {
	t.Parallel()

	second := unitRow()
	second.UnitName = "other"

	_, err := codec.ProfileAttachmentsFromRows("acme", []codec.ProfileAttachmentRow{unitRow(), second},
		func(r codec.ProfileAttachmentRow) codec.ProfileAttachmentRow { return r })
	if !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("one ID on two units: error = %v, want ErrInvalid", err)
	}
}

func TestAttachedObjectsLeavesOutDamagedRows(t *testing.T) {
	t.Parallel()

	bad := unitRow()
	bad.UnitName = ""

	got := codec.AttachedObjects("acme", []codec.ProfileAttachmentRow{bad, unitRow(), unitRow()},
		func(r codec.ProfileAttachmentRow) codec.ProfileAttachmentRow { return r })

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 1 || got[0] != unit.WithUnitID("ws-1") {
		t.Errorf("objects = %+v, want the unit one time", got)
	}
}

func TestRemovedProfileAttachments(t *testing.T) {
	t.Parallel()

	if _, ok := codec.RemovedProfileAttachments(nil); ok {
		t.Error("a change for no attachment")
	}

	c, ok := codec.RemovedProfileAttachments([]string{"pat-b", "pat-a\npat-c", "pat-a"})
	if want := "pat-a\n(an ID that is not valid)\npat-b"; !ok || c.Old == nil || *c.Old != want {
		t.Errorf("change = %+v, want %q", c, want)
	}

	many := make([]string, 0, 103)
	for i := range 103 {
		many = append(many, fmt.Sprintf("pat-%03d", i))
	}

	c, _ = codec.RemovedProfileAttachments(many)
	if lines := strings.Split(*c.Old, "\n"); len(lines) != 101 || lines[100] != "and 3 more" {
		t.Errorf("change of 103 IDs = %d lines, last %q, want 101 and the count", len(lines), lines[len(lines)-1])
	}
}

// TestProfileAttachmentsOfUnit proves that a unit that does not exist, a unit with no
// attachment and a damaged row give three different answers.
func TestProfileAttachmentsOfUnit(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	type row struct{ attached bool }

	convert := func(r row) (codec.ProfileAttachmentRow, bool) {
		var empty codec.ProfileAttachmentRow

		return empty, r.attached
	}

	if _, err = codec.ProfileAttachmentsOfUnit(unit, nil, convert); !errors.Is(err, profile.ErrUnknownObject) {
		t.Errorf("no row = %v, want ErrUnknownObject", err)
	}

	got, err := codec.ProfileAttachmentsOfUnit(unit, []row{{attached: false}}, convert)
	if err != nil || len(got) != 0 {
		t.Errorf("a unit with no attachment = %v, %v, want none and no error", got, err)
	}

	_, err = codec.ProfileAttachmentsOfUnit(unit, []row{{attached: true}}, convert)
	if !errors.Is(err, profile.ErrInvalid) {
		t.Errorf("an attached row with no ID = %v, want ErrInvalid", err)
	}
}
