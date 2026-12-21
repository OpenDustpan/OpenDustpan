package codec_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
)

func TestGraphCollectionsMalformedNameWithMatchingKey(t *testing.T) {
	t.Parallel()
	name, err := codec.GraphCollection("canary/malformed", "canary/malformed")
	if name != "" || !errors.Is(err, collection.ErrInvalidName) || err.Error() != collection.ErrInvalidName.Error() {
		t.Fatalf("malformed name = %q, %v", name, err)
	}
}

// TestGraphCollectionRejects sends hostile stored names to the decode of one
// row alone, as if the store had no check.
func TestGraphCollectionRejects(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{
		{"canary/malformed", ""},
		{"", ""},
		{"Payments", "billing"},
		{"Payments", ""},
		{"Payments", "Payments"},
	} {
		name, err := codec.GraphCollection(c[0], c[1])
		if name != "" || !errors.Is(err, collection.ErrInvalidName) || strings.Contains(err.Error(), "canary") {
			t.Errorf("GraphCollection(%q, %q) = %q, %v, want ErrInvalidName", c[0], c[1], name, err)
		}
	}
	name, err := codec.GraphCollection("Payments", "payments")
	if name != "Payments" || err != nil {
		t.Fatalf("valid row = %q, %v", name, err)
	}
}

// TestGraphUnitsRejects sends hostile batches to the encode alone, as if the
// graph reader had not checked them.
func TestGraphUnitsRejects(t *testing.T) {
	t.Parallel()
	valid := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-web"}
	full := make([]graph.Unit, graph.MaxBatch+1)
	for i := range full {
		full[i] = valid
	}
	if data, err := codec.GraphUnits(full[:graph.MaxBatch]); err != nil || len(data) == 0 {
		t.Fatalf("full batch = %d bytes, %v", len(data), err)
	}
	if data, err := codec.GraphUnits(full); data != nil || !errors.Is(err, graph.ErrInvalidQuery) {
		t.Fatalf("oversize batch = %q, %v, want ErrInvalidQuery", data, err)
	}
	for _, bad := range []graph.Unit{
		{Namespace: "acme", Tool: "opentofu", ID: `canary","namespace":"other`},
		{Namespace: "acme", Tool: `opentofu","id":"canary`, ID: "ws-web"},
		{Namespace: `acme","tool":"canary`, Tool: "opentofu", ID: "ws-web"},
		{Namespace: "acme", Tool: "opentofu", ID: ""},
		{Namespace: "acme", Tool: "", ID: "ws-web"},
		{Namespace: "", Tool: "opentofu", ID: "ws-web"},
	} {
		data, err := codec.GraphUnits([]graph.Unit{valid, bad})
		if data != nil || !errors.Is(err, graph.ErrInvalidUnit) || strings.Contains(err.Error(), "canary") {
			t.Errorf("GraphUnits(%+v) = %q, %v, want ErrInvalidUnit", bad, data, err)
		}
	}
}
