package dirrebind

import "testing"

// TestValidDirectoryHostRefusesAZone proves that the check of the host refuses
// a zone alone, without the check of the URL.
func TestValidDirectoryHostRefusesAZone(t *testing.T) {
	t.Parallel()

	for url, want := range map[string]bool{
		"ldaps://[fe80::1]":         true,
		"ldaps://[fe80::1%25eth0]":  false,
		"ldaps://192.0.2.1:636":     true,
		"ldaps://dir.example.com":   true,
		"ldaps://dir_x.example.com": true,
	} {
		if got := validDirectoryHost(url); got != want {
			t.Errorf("validDirectoryHost(%q) = %t, want %t", url, got, want)
		}
	}
}
