package stack_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// TestRemainingResources proves that only a deployment that the server can read gives a
// count, so a damaged deployment never looks like an empty stack.
func TestRemainingResources(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		deployment string
		want       int64
		err        error
	}{
		{"the stack resource alone", `{"resources":[{"type":"pulumi:pulumi:Stack"}]}`, 0, nil},
		{"no resource", `{"resources":[]}`, 0, nil},
		{"no list of resources", `{"manifest":{}}`, 0, nil},
		{"two resources", `{"resources":[{"type":"pulumi:pulumi:Stack"},{"type":"a:b:C"},{"type":"a:b:D"}]}`, 2, nil},
		{"a resource with no type", `{"resources":[{}]}`, 1, nil},
		{
			"a resource and a create that did not finish",
			`{"resources":[{"type":"a:b:C"}],"pending_operations":[{"type":"creating"}]}`,
			1,
			nil,
		},
		{
			"a create that did not finish",
			`{"resources":[],"pending_operations":[{"type":"creating"}]}`,
			0,
			stack.ErrPendingCreate,
		},
		{"another operation that did not finish", `{"pending_operations":[{"type":"deleting"}]}`, 0, nil},
		{"an unknown operation", `{"pending_operations":[{"type":"odd"}]}`, 0, stack.ErrDeploymentNotReadable},
		{"a repeated list", `{"resources":[{"type":"a:b:C"}],"resources":[]}`, 0, stack.ErrDeploymentNotReadable},
		{
			"a list in two letter cases",
			`{"resources":[{"type":"a:b:C"}],"Resources":[]}`,
			0,
			stack.ErrDeploymentNotReadable,
		},
		{"a list in another letter case", `{"Resources":[{"type":"a:b:C"}]}`, 1, nil},
		{
			"a type in two letter cases",
			`{"resources":[{"type":"a:b:C","Type":"pulumi:pulumi:Stack"}]}`,
			0,
			stack.ErrDeploymentNotReadable,
		},
		{
			"an envelope",
			`{"version":3,"deployment":{"resources":[{"type":"a:b:C"}]}}`,
			0,
			stack.ErrDeploymentNotReadable,
		},
		{"empty", ``, 0, stack.ErrDeploymentNotReadable},
		{"null", `null`, 0, stack.ErrDeploymentNotReadable},
		{"text that is not JSON", `resources`, 0, stack.ErrDeploymentNotReadable},
		{"a list", `[]`, 0, stack.ErrDeploymentNotReadable},
		{"a text as the list of resources", `{"resources":"none"}`, 0, stack.ErrDeploymentNotReadable},
		{"a number as a resource", `{"resources":[1]}`, 0, stack.ErrDeploymentNotReadable},
		{"a cut deployment", `{"resources":[`, 0, stack.ErrDeploymentNotReadable},
		{"text after the deployment", `{"resources":[]} x`, 0, stack.ErrDeploymentNotReadable},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := stack.RemainingResources([]byte(tc.deployment))
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatalf("RemainingResources = %d, %v; want %d, %v", got, err, tc.want, tc.err)
			}
		})
	}
}
