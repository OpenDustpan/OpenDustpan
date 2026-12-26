package workspace

import "testing"

// TestStateVersionRepeats sends each write that differs in one value from the
// write that made the current version. Only the same write counts as a repeat.
func TestStateVersionRepeats(t *testing.T) {
	t.Parallel()

	receipt := UploadReceipt{MD5: [16]byte{1}, Size: 7}

	version := func(lock, holder string, received UploadReceipt) StateVersion {
		var sv StateVersion

		sv.LockID, sv.Holder, sv.Received = lock, holder, received

		return sv
	}

	none := UploadReceipt{MD5: [16]byte{}, Size: 0}
	first := version("lock-1", "alice", receipt)

	newer, foreign := first, first
	newer.Serial = 1
	foreign.Lineage = "other"

	cases := []struct {
		name          string
		sent, current StateVersion
		want          bool
	}{
		{name: "the same write", sent: first, current: first, want: true},
		{
			name: "no lock", sent: version("", "alice", receipt), current: version("", "alice", receipt), want: false,
		},
		{name: "another lock", sent: version("lock-2", "alice", receipt), current: first, want: false},
		{name: "another serial", sent: newer, current: first, want: false},
		{name: "another lineage", sent: foreign, current: first, want: false},
		{name: "another holder", sent: version("lock-1", "bob", receipt), current: first, want: false},
		{
			name: "other bytes of the same size",
			sent: version("lock-1", "alice", UploadReceipt{MD5: [16]byte{2}, Size: 7}), current: first, want: false,
		},
		{
			name: "another size",
			sent: version("lock-1", "alice", UploadReceipt{MD5: [16]byte{1}, Size: 8}), current: first, want: false,
		},
		{
			name: "a current version with no receipt",
			sent: version("lock-1", "alice", none), current: version("lock-1", "alice", none),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := tc.sent.repeats(tc.current); got != tc.want {
				t.Fatalf("repeats = %v, want %v", got, tc.want)
			}
		})
	}
}
