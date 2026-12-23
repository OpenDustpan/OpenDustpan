package dirrebind_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// rebindTime is the time of each rebind of these tests.
func rebindTime() time.Time { return time.Date(2026, time.October, 16, 9, 0, 0, 0, time.UTC) }

// TestNewDirectoryRebind sends hostile input to the constructor. No error may
// hold the URL, because a URL can hold a password.
func TestNewDirectoryRebind(t *testing.T) {
	t.Parallel()

	const good, reason = "ldaps://ldap.example.org", "the directory moved"

	for name, tc := range map[string]struct {
		want            error
		id, url, reason string
	}{
		"a good request":          {want: nil, id: "corp", url: good, reason: reason},
		"no ID":                   {want: session.ErrInvalidProvider, id: "", url: good, reason: reason},
		"an ID with a colon":      {want: session.ErrInvalidProvider, id: "corp:alice", url: good, reason: reason},
		"an ID with a wildcard":   {want: session.ErrInvalidProvider, id: "corp%", url: good, reason: reason},
		"an ID with a line break": {want: session.ErrInvalidProvider, id: "corp\n", url: good, reason: reason},
		"no URL":                  {want: session.ErrDirectoryURL, id: "corp", url: "", reason: reason},
		"another scheme":          {want: session.ErrDirectoryURL, id: "corp", url: "https://secret.example", reason: reason},
		"credentials in the URL":  {want: session.ErrDirectoryURL, id: "corp", url: "ldaps://u@secret.example", reason: reason},
		"a path":                  {want: session.ErrDirectoryURL, id: "corp", url: good + "/dc=secret", reason: reason},
		"port 0":                  {want: session.ErrDirectoryURL, id: "corp", url: good + ":0", reason: reason},
		"no reason":               {want: dirrebind.ErrReason, id: "corp", url: good, reason: ""},
		"a blank reason":          {want: dirrebind.ErrReason, id: "corp", url: good, reason: " \t"},
		"a line break": {
			want: audit.ErrInvalidReason, id: "corp", url: good, reason: "moved\nforged line",
		},
		"a long reason": {
			want: audit.ErrInvalidReason, id: "corp", url: good, reason: strings.Repeat("a", audit.MaxReasonLen+1),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r, err := dirrebind.New(tc.id, tc.url, tc.reason, rebindTime())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}

			if err != nil {
				if strings.Contains(err.Error(), "secret") {
					t.Errorf("err = %q, want it without the URL", err)
				}

				return
			}

			if r.ID() != "corp" || r.Binding() != "ldap:"+good || !r.At().Equal(rebindTime()) {
				t.Errorf("rebind = %q %q %v", r.ID(), r.Binding(), r.At())
			}
		})
	}
}

// TestDirectoryRebindAllow is the table of the records that a rebind may and
// may not replace.
func TestDirectoryRebindAllow(t *testing.T) {
	t.Parallel()

	r, err := dirrebind.New("corp", "ldaps://new.example.org", "moved", rebindTime())
	if err != nil {
		t.Fatalf("new rebind: %v", err)
	}

	people := func(total, directory, other int64) dirrebind.Principals {
		return dirrebind.Principals{Total: total, Directory: directory, Other: other, SignedIn: directory + other}
	}

	const ldap, oidc = "ldap:ldaps://ldap.example.org", "https://idp.example"

	for name, tc := range map[string]struct {
		want error
		rec  dirrebind.Record
	}{
		"a directory":                       {nil, dirrebind.Record{Binding: ldap, StoredMode: "", Principals: people(0, 0, 0)}},
		"a stored directory":                {nil, dirrebind.Record{Binding: ldap, StoredMode: session.ModeLDAP, Principals: people(1, 1, 0)}},
		"an issuer":                         {dirrebind.ErrNotDirectory, dirrebind.Record{Binding: oidc, StoredMode: "", Principals: people(1, 0, 1)}},
		"an OAuth record":                   {dirrebind.ErrNotDirectory, dirrebind.Record{Binding: "oauth:" + ldap, StoredMode: "", Principals: people(0, 0, 0)}},
		"a directory with a stored OIDC ID": {dirrebind.ErrNotDirectory, dirrebind.Record{Binding: ldap, StoredMode: session.ModeOIDC, Principals: people(0, 0, 0)}},
		"a lost record with a stored OIDC":  {dirrebind.ErrNotDirectory, dirrebind.Record{Binding: "", StoredMode: session.ModeOIDC, Principals: people(1, 1, 0)}},
		"nothing":                           {session.ErrProviderNotFound, dirrebind.Record{Binding: "", StoredMode: "", Principals: people(0, 0, 0)}},
		"a lost record":                     {nil, dirrebind.Record{Binding: "", StoredMode: "", Principals: people(2, 1, 0)}},
		"a lost record of mixed people":     {dirrebind.ErrNotDirectory, dirrebind.Record{Binding: "", StoredMode: "", Principals: people(2, 1, 1)}},
		"a lost record of local people":     {dirrebind.ErrNotDirectory, dirrebind.Record{Binding: "", StoredMode: "", Principals: people(2, 0, 0)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := r.Allow(tc.rec); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// unusedStore fails the test when the service calls it.
type unusedStore struct{ t *testing.T }

// RebindDirectory implements dirrebind.Store.
func (s unusedStore) RebindDirectory(
	context.Context, dirrebind.Rebind, audit.Entry, dirrebind.Check,
) (dirrebind.Result, error) {
	s.t.Error("the service called the store")

	return dirrebind.Result{}, errors.ErrUnsupported
}

// TestServiceRefusesBeforeTheStore proves that the service never calls the
// store with no check of the caller, or with input that New refuses.
func TestServiceRefusesBeforeTheStore(t *testing.T) {
	t.Parallel()

	svc, err := dirrebind.NewService(unusedStore{t: t}, rebindTime)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}

	var e audit.Entry

	in := dirrebind.Input{ProviderID: "corp", URL: "ldaps://new.example.org", Reason: "moved"}
	if _, err := svc.Rebind(t.Context(), e, in, nil); !errors.Is(err, session.ErrInvalidProvider) {
		t.Errorf("no check = %v, want ErrInvalidProvider", err)
	}

	allow := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	in.Reason = ""

	if _, err := svc.Rebind(t.Context(), e, in, allow); !errors.Is(err, dirrebind.ErrReason) {
		t.Errorf("no reason = %v, want ErrReason", err)
	}

	if _, err := dirrebind.NewService(nil, rebindTime); !errors.Is(err, session.ErrMissingDependency) {
		t.Errorf("no store = %v, want ErrMissingDependency", err)
	}
}
