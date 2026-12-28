package backup

import (
	"fmt"
	"strings"
	"testing"
)

// The restore row stores the repair of a live database file that is not
// private. It does not store the path, which only the server log names. The
// restore ends at the first refusal, because only a person can repair the file.
func TestStoredTextOfALiveFileNamesTheRepair(t *testing.T) {
	t.Parallel()

	const path = "/srv/private/dustpan.db"

	for _, tc := range []struct {
		err     error
		command string
	}{
		{err: ErrLiveDatabaseWide, command: "run chmod 600"},
		{err: ErrLiveDatabaseLinked, command: "run find / -samefile"},
	} {
		cause := fmt.Errorf("swap: %w: %q", tc.err, path)

		text := sanitizeRestoreError(cause)
		if text != tc.err.Error() || !strings.Contains(text, tc.command) || strings.Contains(text, path) {
			t.Errorf("stored text = %q, want the text of the error with %q and no path", text, tc.command)
		}

		if !permanentRestoreError(cause) {
			t.Errorf("%v gets a new try, want the end of the restore", tc.err)
		}
	}
}
