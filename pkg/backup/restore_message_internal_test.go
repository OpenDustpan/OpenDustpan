package backup

import (
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/secret"
)

// TestSecretRestoreMessageNamesTheServerKey proves that the stored text of a
// restore that the key of the server cannot open tells the operator to start
// the server with the key of the backup. The restore command does not read the
// key, so the text must not ask to set it in the shell of the command.
func TestSecretRestoreMessageNamesTheServerKey(t *testing.T) {
	t.Parallel()

	const start = "start the server with the key that made the backup " +
		"(DUSTPAN_KEY_ENCRYPTION_KEY or DUSTPAN_KEY_ENCRYPTION_KEY_FILE)"

	for _, tc := range []struct {
		err  error
		want string
	}{
		{err: secret.ErrKeyNotConfigured, want: "the server has no key-encryption key to open the backup: " + start},
		{err: secret.ErrWrapperMismatch, want: "the key of this server does not open the backup: " + start},
		{err: secret.ErrDecrypt, want: "the key of this server does not open the backup: " + start},
	} {
		if got, ok := secretRestoreMessage(fmt.Errorf("restore: %w", tc.err)); !ok || got != tc.want {
			t.Errorf("secretRestoreMessage(%v) = %q, %v, want %q", tc.err, got, ok, tc.want)
		}
	}
}

// TestSecretRestoreMessageNamesEachKeyNotHeld proves that the stored text
// names each wrapper ID that the server does not hold, that a hostile ID
// stays quoted on one line, and that a long list ends in a count.
func TestSecretRestoreMessageNamesEachKeyNotHeld(t *testing.T) {
	t.Parallel()

	const start = ": start the server with the key that made the backup " +
		"(DUSTPAN_KEY_ENCRYPTION_KEY or DUSTPAN_KEY_ENCRYPTION_KEY_FILE)"

	many := make([]string, maxNamedWrappers+3)
	for i := range many {
		many[i] = "k"
	}

	for _, tc := range []struct {
		cause error
		want  string
		ids   []string
	}{
		{
			cause: secret.ErrWrapperMismatch, ids: []string{"kek-1", "kek-2"},
			want: `the key of this server does not open the backup (keys not held: "kek-1", "kek-2")` + start,
		},
		{
			cause: secret.ErrKeyNotConfigured, ids: []string{"kek\nline"},
			want: `the server has no key-encryption key to open the backup (keys not held: "kek\nline")` + start,
		},
		{
			cause: secret.ErrWrapperMismatch, ids: many,
			want: "the key of this server does not open the backup (keys not held: " +
				strings.Repeat(`"k", `, maxNamedWrappers-1) + `"k" and 3 more)` + start,
		},
	} {
		err := fmt.Errorf("restore: %w", &MissingKeysError{WrapperIDs: tc.ids, cause: tc.cause})
		if got, ok := secretRestoreMessage(err); !ok || got != tc.want {
			t.Errorf("secretRestoreMessage = %q, %v, want %q", got, ok, tc.want)
		}
	}
}
