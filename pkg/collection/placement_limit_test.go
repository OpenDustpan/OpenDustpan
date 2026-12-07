package collection_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
)

// TestPlacementServiceCreateRuleLimit sends a create to a namespace that holds
// the most rules. The service refuses it before any write, as if the store did
// not count the rules.
func TestPlacementServiceCreateRuleLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		stored     int
		wantErr    error
		wantWrites int
	}{
		{name: "one rule below the limit", stored: collection.MaxPlacementRules - 1, wantErr: nil, wantWrites: 1},
		{
			name: "at the limit", stored: collection.MaxPlacementRules,
			wantErr: collection.ErrTooManyPlacementRules, wantWrites: 0,
		},
		{
			name: "above the limit", stored: collection.MaxPlacementRules + 5,
			wantErr: collection.ErrTooManyPlacementRules, wantWrites: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &uncheckedRules{PlacementStore: nil, writes: 0, rules: make([]collection.Rule, tc.stored)}

			svc, err := collection.NewPlacementService(collection.PlacementConfig{
				Store: store, Namespaces: placementNamespaces{Store: nil}, Now: nil,
			})
			if err != nil {
				t.Fatal(err)
			}

			in := collection.RuleInput{
				Tool: collection.ToolPulumi, Project: "web", Stack: "*", CollectionID: "col-payments", Position: 0,
			}

			var entry audit.Entry

			entry.Subject = "tester"

			_, err = svc.Create(t.Context(), "acme", in, entry)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Create = %v, want %v", err, tc.wantErr)
			}

			if store.writes != tc.wantWrites {
				t.Fatalf("writes = %d, want %d", store.writes, tc.wantWrites)
			}
		})
	}
}
