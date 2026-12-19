package access

import (
	"slices"
	"testing"
)

// TestCauseOfFollowsTheActAsPath proves that the cause of a grant names the
// act-as path from the root of the walk to the principal that holds the
// grant, and that a loop in the edges ends the path.
func TestCauseOfFollowsTheActAsPath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		root    string
		holders map[string]string
		edges   map[string]string
		grant   string
		want    []string
	}{
		{
			name: "a grant of the group has no path", root: "",
			holders: map[string]string{"grt-own": ""}, edges: map[string]string{},
			grant: "grt-own", want: nil,
		},
		{
			name: "two edges from the group", root: "",
			holders: map[string]string{"grt-a": "", "grt-b": "prn-a", "grt-op": "prn-b"},
			edges:   map[string]string{"prn-a": "grt-a", "prn-b": "grt-b"},
			grant:   "grt-op", want: []string{"prn-a", "prn-b"},
		},
		{
			name: "the root of a principal walk is not in the path", root: "prn-root",
			holders: map[string]string{"grt-a": "prn-root", "grt-op": "prn-a"},
			edges:   map[string]string{"prn-root": "", "prn-a": "grt-a"},
			grant:   "grt-op", want: []string{"prn-a"},
		},
		{
			name: "a loop in the edges ends the path", root: "",
			holders: map[string]string{"grt-a": "prn-b", "grt-b": "prn-a"},
			edges:   map[string]string{"prn-a": "grt-a", "prn-b": "grt-b"},
			grant:   "grt-b", want: []string{"prn-b", "prn-a"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := ReachConfig{
				Grants: nil, Roles: nil, Callers: nil, Principals: nil,
				Collections: nil, Units: nil, Settings: nil, Now: nil, profiles: nil,
			}

			w := newReachWalker(cfg, tc.root)
			w.holders = tc.holders
			w.edges = tc.edges

			got := w.causeOf(tc.grant)
			if got.grantID != tc.grant || !slices.Equal(got.actAs, tc.want) {
				t.Errorf("causeOf(%q) = %+v, want grant %q and path %v", tc.grant, got, tc.grant, tc.want)
			}
		})
	}
}
