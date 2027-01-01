package session

import (
	"testing"

	"opendustpan.org/opendustpan/internal/directoryconf"
)

// TestApplyDirectoryKeepsTheDirectory sends a change of the URL and of the subject
// attribute straight to applyDirectory, as if no check refused it before. Both stay,
// and the other fields change.
func TestApplyDirectoryKeepsTheDirectory(t *testing.T) {
	t.Parallel()

	s, c := new(directoryconf.Settings), new(directoryconf.Change)
	s.URL, s.Subject, s.BaseDN = "ldaps://dir.example.org", "entryUUID", "dc=old"

	url, subject, base := "ldaps://evil.example.org", "objectGUID", "dc=new"
	c.URL, c.Subject, c.BaseDN = &url, &subject, &base

	applyDirectory(s, c)

	if s.URL != "ldaps://dir.example.org" || s.Subject != "entryUUID" || s.BaseDN != base {
		t.Errorf("settings = %q, %q, %q; want the old URL and subject and the new base", s.URL, s.Subject, s.BaseDN)
	}
}
