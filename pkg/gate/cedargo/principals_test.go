package cedargo_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

// TestLimitPrincipalIDs proves that each place where a limit can name a
// principal gives its ID, so the save can check each one.
func TestLimitPrincipalIDs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, text string
		want       []string
	}{
		{
			name: "no principal",
			text: `forbid (principal, action, resource);`,
			want: []string{},
		},
		{
			name: "the principal scope",
			text: `forbid (principal == OpenDustpan::Principal::"prn-a", action, resource);`,
			want: []string{"prn-a"},
		},
		{
			name: "an unless clause",
			text: `forbid (principal, action, resource) unless { principal == OpenDustpan::Principal::"prn-b" };`,
			want: []string{"prn-b"},
		},
		{
			name: "a set in a when clause",
			text: `forbid (principal, action, resource) when { [OpenDustpan::Principal::"prn-c", ` +
				`OpenDustpan::Principal::"prn-a"].contains(principal) };`,
			want: []string{"prn-a", "prn-c"},
		},
		{
			name: "a group is not a principal",
			text: `forbid (principal in OpenDustpan::Group::"grp-a", action, resource);`,
			want: []string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := cedargo.LimitPrincipalIDs(tc.text)
			if err != nil {
				t.Fatalf("LimitPrincipalIDs = %v", err)
			}

			if !slices.Equal(got, tc.want) {
				t.Fatalf("LimitPrincipalIDs = %q, want %q", got, tc.want)
			}
		})
	}

	if _, err := cedargo.LimitPrincipalIDs(`forbid (`); err == nil {
		t.Fatal("LimitPrincipalIDs of a text that does not parse = nil, want an error")
	}
}
