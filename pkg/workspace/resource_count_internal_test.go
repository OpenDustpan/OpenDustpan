package workspace

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// TestCountManagedResources counts the resources of good states and of states
// that try to hide one. A state that the server cannot read for certain must
// never count as empty.
func TestCountManagedResources(t *testing.T) {
	t.Parallel()

	const instance = `{"index_key":0,"attributes":{"id":"i-1"}}`

	managed := func(instances string) string {
		return `{"version":4,"resources":[{"mode":"managed","type":"t","name":"n","instances":` + instances + `}]}`
	}

	for name, tc := range map[string]struct {
		state string
		want  ResourceCount
	}{
		"no resources":                      {`{"version":4,"resources":[]}`, ResourcesNone},
		"space around each token":           {" {\n\"version\" : 4 , \"resources\" : [ ] } \n", ResourcesNone},
		"data sources only":                 {`{"version":4,"resources":[{"mode":"data","instances":[` + instance + `]}]}`, ResourcesNone},
		"managed resource with no instance": {managed(`[]`), ResourcesNone},
		"one instance":                      {managed(`[` + instance + `]`), ResourcesSome},
		"one deposed instance":              {managed(`[{"deposed":"abc","attributes":{}}]`), ResourcesSome},
		"instances before the mode": {
			`{"resources":[{"instances":[` + instance + `],"mode":"managed"}],"version":4}`, ResourcesSome,
		},
		"escaped member names": {
			`{"version":4,"\u0072esources":[{"mode":"managed","instances":[{}]}]}`, ResourcesSome,
		},
		"an output with the name resources": {
			`{"version":4,"outputs":{"resources":{"value":[]}},"resources":[{"mode":"managed","instances":[{}]}]}`,
			ResourcesSome,
		},

		"encrypted state":         {`{"version":4,"resources":[],"encrypted_data":"x"}`, ResourcesNotReadable},
		"no resources member":     {`{"version":4}`, ResourcesNotReadable},
		"null resources":          {`{"version":4,"resources":null}`, ResourcesNotReadable},
		"resources is an object":  {`{"version":4,"resources":{}}`, ResourcesNotReadable},
		"a resource is a string":  {`{"version":4,"resources":["managed"]}`, ResourcesNotReadable},
		"no instances member":     {`{"version":4,"resources":[{"mode":"managed"}]}`, ResourcesNotReadable},
		"null instances":          {managed(`null`), ResourcesNotReadable},
		"instances is an object":  {managed(`{}`), ResourcesNotReadable},
		"an instance is a number": {managed(`[1]`), ResourcesNotReadable},
		"no mode":                 {`{"version":4,"resources":[{"instances":[]}]}`, ResourcesNotReadable},
		"unknown mode":            {`{"version":4,"resources":[{"mode":"other","instances":[]}]}`, ResourcesNotReadable},
		"mode is a number":        {`{"version":4,"resources":[{"mode":1,"instances":[]}]}`, ResourcesNotReadable},
		"long mode": {
			`{"version":4,"resources":[{"mode":"` + strings.Repeat("m", 100) + `","instances":[]}]}`, ResourcesNotReadable,
		},
		"another version":   {`{"version":3,"resources":[]}`, ResourcesNotReadable},
		"version is a text": {`{"version":"4","resources":[]}`, ResourcesNotReadable},
		"no version":        {`{"resources":[]}`, ResourcesNotReadable},
		"resources twice":   {`{"version":4,"resources":[{"mode":"managed","instances":[{}]}],"resources":[]}`, ResourcesNotReadable},
		"resources, other case": {
			`{"version":4,"resources":[],"Resources":[{"mode":"managed","instances":[{}]}]}`, ResourcesNotReadable,
		},
		"mode twice": {
			`{"version":4,"resources":[{"mode":"managed","mode":"data","instances":[{}]}]}`, ResourcesNotReadable,
		},
		"instances, other case": {
			`{"version":4,"resources":[{"mode":"managed","instances":[],"INSTANCES":[{}]}]}`, ResourcesNotReadable,
		},
		"text after the state": {`{"version":4,"resources":[]}{}`, ResourcesNotReadable},
		"cut state":            {`{"version":4,"resources":[`, ResourcesNotReadable},
		"cut state after an instance": {
			`{"version":4,"resources":[{"mode":"managed","instances":[{}]}`, ResourcesNotReadable,
		},
		"empty":    {``, ResourcesNotReadable},
		"not JSON": {`resources: []`, ResourcesNotReadable},
		"an array": {`[]`, ResourcesNotReadable},
		"deep nesting": {
			`{"version":4,"x":` + strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000) + `,"resources":[]}`,
			ResourcesNotReadable,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := countResources(strings.NewReader(tc.state))
			if err != nil || got != tc.want {
				t.Fatalf("count = %v, %v, want %v", got, err, tc.want)
			}

			// The size of a read changes nothing.
			got, err = countResources(iotest.OneByteReader(strings.NewReader(tc.state)))
			if err != nil || got != tc.want {
				t.Fatalf("count byte by byte = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}

// TestCountOfAFailedReadIsAnError reads a state from a store that fails in the
// middle. The count must be an error: "not readable" would ask for an override
// although the next try can read the state.
func TestCountOfAFailedReadIsAnError(t *testing.T) {
	t.Parallel()

	r := io.MultiReader(strings.NewReader(`{"version":4,"resources":[`), iotest.ErrReader(errStoreGone))

	if got, err := countResources(r); !errors.Is(err, errStoreGone) || got != 0 {
		t.Fatalf("count = %v, %v, want no result and the error of the store", got, err)
	}
}

var errStoreGone = errors.New("the store does not answer")
