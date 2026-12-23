package profile_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

func attachmentUnit(t *testing.T) identity.Object {
	t.Helper()

	o, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	return o
}

func validAttachmentParams(t *testing.T) profile.AttachmentParams {
	t.Helper()

	return profile.AttachmentParams{
		ID: "pat-abc123", Profile: "prf-abc123", Object: attachmentUnit(t).WithUnitID("ws-1"), Tag: "stable",
		Position: 1, Authority: "usr-1", CreatedBy: "alice", CreatedAt: sessionStartTime(), Version: 1,
	}
}

func TestNewAttachment(t *testing.T) {
	t.Parallel()

	unit := attachmentUnit(t)
	collection := identity.CollectionObject("acme", "payments")

	tests := []struct {
		name   string
		change func(p *profile.AttachmentParams)
		ok     bool
	}{
		{"a unit", func(*profile.AttachmentParams) {}, true},
		{"a collection", func(p *profile.AttachmentParams) { p.Object = collection.WithCollectionID("col-1") }, true},
		{"a namespace", func(p *profile.AttachmentParams) { p.Object = identity.NamespaceObject("acme") }, true},
		{"the last position", func(p *profile.AttachmentParams) { p.Position = profile.MaxAttachmentPosition }, true},
		{"an ID without the prefix", func(p *profile.AttachmentParams) { p.ID = "abc123" }, false},
		{"an ID that is only the prefix", func(p *profile.AttachmentParams) { p.ID = "pat-" }, false},
		{"an ID with a slash", func(p *profile.AttachmentParams) { p.ID = "pat-a/b" }, false},
		{"an ID with a newline", func(p *profile.AttachmentParams) { p.ID = "pat-a\nb" }, false},
		{"a profile name in place of its ID", func(p *profile.AttachmentParams) { p.Profile = "payments/aws" }, false},
		{"a unit with no stable ID", func(p *profile.AttachmentParams) { p.Object = unit }, false},
		{"a unit ID with a newline", func(p *profile.AttachmentParams) { p.Object = unit.WithUnitID("ws\n1") }, false},
		{"a collection with no stable ID", func(p *profile.AttachmentParams) { p.Object = collection }, false},
		{"a principal", func(p *profile.AttachmentParams) { p.Object = identity.PrincipalObject("usr-1") }, false},
		{"the server", func(p *profile.AttachmentParams) { p.Object = identity.ServerObject() }, false},
		{"the caller", func(p *profile.AttachmentParams) { p.Object = identity.CallerObject() }, false},
		{"no object", func(p *profile.AttachmentParams) { p.Object = identity.Object{} }, false},
		{"a namespace that is not valid", func(p *profile.AttachmentParams) {
			p.Object = identity.NamespaceObject("../acme")
		}, false},
		{"a tag that is not valid", func(p *profile.AttachmentParams) { p.Tag = "Stable!" }, false},
		{"position 0", func(p *profile.AttachmentParams) { p.Position = 0 }, false},
		{"a position above the last", func(p *profile.AttachmentParams) {
			p.Position = profile.MaxAttachmentPosition + 1
		}, false},
		{"no authority", func(p *profile.AttachmentParams) { p.Authority = "" }, false},
		{"an authority with a slash", func(p *profile.AttachmentParams) { p.Authority = "a/b" }, false},
		{"no creator", func(p *profile.AttachmentParams) { p.CreatedBy = "" }, false},
		{"a creator with a newline", func(p *profile.AttachmentParams) { p.CreatedBy = "a\nb" }, false},
		{"a creator that is too long", func(p *profile.AttachmentParams) {
			p.CreatedBy = strings.Repeat("a", profile.MaxAttachmentCreatorBytes+1)
		}, false},
		{"no time", func(p *profile.AttachmentParams) { p.CreatedAt = time.Time{} }, false},
		{"version 0", func(p *profile.AttachmentParams) { p.Version = 0 }, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			p := validAttachmentParams(t)
			tc.change(&p)

			_, err := profile.NewAttachment(p)
			if tc.ok && err != nil {
				t.Fatalf("NewAttachment = %v, want no error", err)
			}

			if !tc.ok && !errors.Is(err, profile.ErrInvalid) {
				t.Fatalf("NewAttachment = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestNewAttachmentTagDefault(t *testing.T) {
	t.Parallel()

	p := validAttachmentParams(t)
	p.Tag = ""

	a, err := profile.NewAttachment(p)
	if err != nil || a.Tag() != profile.TagLatest {
		t.Fatalf("tag = %q, %v, want latest", a.Tag(), err)
	}
}

func TestAttachmentAuthorityIsADenial(t *testing.T) {
	t.Parallel()

	if !errors.Is(profile.ErrAttachmentAuthority, identity.ErrDenied) {
		t.Fatal("ErrAttachmentAuthority must wrap identity.ErrDenied")
	}
}

func TestAttachmentFilterCheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(f *profile.AttachmentFilter)
		ok     bool
	}{
		{"each attachment", func(*profile.AttachmentFilter) {}, true},
		{"one object", func(f *profile.AttachmentFilter) { f.Object = identity.NamespaceObject("acme") }, true},
		{"limit 0", func(f *profile.AttachmentFilter) { f.Limit = 0 }, false},
		{
			"a limit above the page",
			func(f *profile.AttachmentFilter) { f.Limit = profile.MaxAttachmentPage + 1 },
			false,
		},
		{"a profile name", func(f *profile.AttachmentFilter) { f.Profile = "payments" }, false},
		{"a cursor that is not an ID", func(f *profile.AttachmentFilter) { f.After = "x' OR 1=1" }, false},
		{"an object of another namespace", func(f *profile.AttachmentFilter) {
			f.Object = identity.NamespaceObject("globex")
		}, false},
		{"an object that holds no attachment", func(f *profile.AttachmentFilter) {
			f.Object = identity.ServerObject()
		}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := profile.AttachmentFilter{
				Namespace: "acme", Profile: "", Object: identity.Object{}, After: "", Limit: 1,
			}
			tc.change(&f)

			if err := f.Check(); tc.ok != (err == nil) || (!tc.ok && !errors.Is(err, profile.ErrInvalid)) {
				t.Fatalf("Check = %v, want ok %t", err, tc.ok)
			}
		})
	}
}
