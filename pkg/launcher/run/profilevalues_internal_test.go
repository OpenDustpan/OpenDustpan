package run

import "testing"

// TestMovesToolFiles names each variable that moves the files of a tool, with no help
// from the rule of the profiles.
func TestMovesToolFiles(t *testing.T) {
	t.Parallel()

	for name, want := range map[string]bool{
		"XDG_DATA_HOME": true, "xdg_data_home": true, "PULUMI_CREDENTIALS_PATH": true, "AWS_REGION": false,
	} {
		if got := movesToolFiles(name); got != want {
			t.Errorf("movesToolFiles(%s) = %t, want %t", name, got, want)
		}
	}
}
