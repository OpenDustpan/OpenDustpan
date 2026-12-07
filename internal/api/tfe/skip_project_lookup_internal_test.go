package tfe

import "testing"

// TestSkipProjectLookup sends each value straight to the early-return check of
// projectCollection, as if the name rules that follow it refused nothing.
func TestSkipProjectLookup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		project string
		want    bool
	}{
		{name: "empty project", project: "", want: true},
		{name: "any-project pattern", project: "*", want: true},
		{name: "valid collection name", project: "payments", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := skipProjectLookup(tt.project); got != tt.want {
				t.Fatalf("skipProjectLookup(%q) = %t, want %t", tt.project, got, tt.want)
			}
		})
	}
}
