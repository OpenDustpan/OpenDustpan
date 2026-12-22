package codec_test

import (
	"errors"
	"math"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/backup"
)

func TestCheckBackupFailoverVersion(t *testing.T) {
	t.Parallel()

	const limit = int64(1) << 40

	for _, tc := range []struct {
		name          string
		version, used int64
		refused       bool
	}{
		{"lowest", 1, 0, false},
		{"limit", limit, 0, false},
		{"own version above the limit", limit + 5, limit + 5, false},
		{"zero", 0, 0, true},
		{"negative", -1, 0, true},
		{"above the limit", limit + 1, 0, true},
		{"above the own version", limit + 6, limit + 5, true},
		{"one below the end of the range", math.MaxInt64 - 1, 7, true},
		{"end of the range", math.MaxInt64, 7, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := codec.CheckBackupFailoverVersion("acme", tc.version, tc.used)
			if !tc.refused {
				if err != nil {
					t.Fatalf("check = %v, want no error", err)
				}

				return
			}

			if err == nil || !errors.Is(err, backup.ErrCorrupt) ||
				!strings.Contains(err.Error(), `"acme"`) {
				t.Fatalf("check = %v, want ErrCorrupt that names the namespace", err)
			}
		})
	}
}

func TestNextFailoverVersion(t *testing.T) {
	t.Parallel()

	if got, err := codec.NextFailoverVersion(math.MaxInt64 - 1); err != nil || got != math.MaxInt64 {
		t.Fatalf("next = %d, %v, want the end of the range", got, err)
	}

	for _, used := range []int64{math.MaxInt64, -1} {
		if got, err := codec.NextFailoverVersion(used); !errors.Is(err, codec.ErrFailoverVersionsUsedUp) {
			t.Errorf("next after %d = %d, %v, want ErrFailoverVersionsUsedUp", used, got, err)
		}
	}
}
