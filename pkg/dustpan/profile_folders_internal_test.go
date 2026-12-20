package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// folderStore is a profile store that answers Get from a map by ID. Each
// other method is not used: the nil interface fails the test.
type folderStore struct {
	profile.Store

	byID  map[profile.ID]profile.Profile
	err   error
	asked []profile.Ref
}

func (s *folderStore) Get(_ context.Context, ns namespace.Name, ref profile.Ref) (profile.Profile, error) {
	s.asked = append(s.asked, ref)

	if s.err != nil {
		return profile.Profile{}, s.err
	}

	p, ok := s.byID[ref.ID]
	if !ok || p.Namespace != ns {
		return profile.Profile{}, profile.ErrNotFound
	}

	return p, nil
}

func storedProfile(id profile.ID, ns namespace.Name, name profile.Name) profile.Profile {
	return profile.Profile{
		ID: id, Namespace: ns, Name: name, Latest: 1,
		CreatedAt: time.Unix(0, 0), CreatedBy: "prn-1", UpdatedAt: time.Unix(0, 0), DeletionProtection: false,
	}
}

// errFolderRead is the error of a profile store that fails each read.
var errFolderRead = errors.New("profile store read failed")

func mustProfileObject(t *testing.T, ns namespace.Name, id string) identity.Object {
	t.Helper()

	obj, err := identity.ProfileObject(ns, id)
	if err != nil {
		t.Fatal(err)
	}

	return obj
}

// TestStoreProfileFoldersHostile sends hostile cases straight to the folder
// port of the wiring: an object that is not a profile, a store that answers
// another profile, and a store error. Each one fails closed. The port reads
// the store by ID only, never by a name.
func TestStoreProfileFoldersHostile(t *testing.T) {
	t.Parallel()

	byID := map[profile.ID]profile.Profile{
		"prf-aws": storedProfile("prf-aws", "acme", "payments/aws"),
		// A store that answers another profile for this ID.
		"prf-other": storedProfile("prf-aws", "acme", "payments/aws"),
	}

	cases := []struct {
		name    string
		obj     identity.Object
		readErr error
		folder  string
		found   bool
		wantErr error
	}{
		{
			name:    "live",
			obj:     mustProfileObject(t, "acme", "prf-aws"),
			readErr: nil,
			folder:  "payments",
			found:   true,
			wantErr: nil,
		},
		{
			name:    "unknown",
			obj:     mustProfileObject(t, "beta", "prf-aws"),
			readErr: nil,
			folder:  "",
			found:   false,
			wantErr: nil,
		},
		{
			name:    "namespace",
			obj:     identity.NamespaceObject("acme"),
			readErr: nil,
			folder:  "",
			found:   false,
			wantErr: identity.ErrInvalidObject,
		},
		{
			name:    "another answered profile",
			obj:     mustProfileObject(t, "acme", "prf-other"),
			readErr: nil,
			folder:  "",
			found:   false,
			wantErr: access.ErrInvalid,
		},
		{
			name:    "store error",
			obj:     mustProfileObject(t, "acme", "prf-aws"),
			readErr: errFolderRead,
			folder:  "",
			found:   false,
			wantErr: errFolderRead,
		},
	}

	for _, tc := range cases {
		st := &folderStore{Store: nil, byID: byID, err: tc.readErr, asked: nil}

		folder, found, err := storeProfileFolders{store: st}.ProfileFolder(t.Context(), tc.obj)
		if !errors.Is(err, tc.wantErr) || folder != tc.folder || found != tc.found {
			t.Errorf(
				"%s: folder = %q, %t, %v, want %q, %t, %v",
				tc.name,
				folder,
				found,
				err,
				tc.folder,
				tc.found,
				tc.wantErr,
			)
		}

		for _, ref := range st.asked {
			if ref.ID == "" || ref.Name != "" {
				t.Errorf("%s: the port read the store by %+v, want by ID", tc.name, ref)
			}
		}
	}
}
