package codec_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

func TestContextBatchValidation(t *testing.T) {
	t.Parallel()
	unit := objectcontext.UnitRef(graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-1"})
	oversized := make([]objectcontext.Ref, objectcontext.MaxBatch+1)
	for i := range oversized {
		oversized[i] = unit
	}
	bad := unit
	bad.Namespace = "beta"
	for name, refs := range map[string][]objectcontext.Ref{
		"empty":                  nil,
		"oversized":              oversized,
		"foreign unit":           {unit, bad},
		"invalid after fallback": {objectcontext.ResourceRef(unit.Unit, "web"), bad},
	} {
		if data, err := codec.ContextBatch(refs); data != nil || !errors.Is(err, objectcontext.ErrInvalidObject) {
			t.Errorf("%s: got %d bytes, %v, want invalid object", name, len(data), err)
		}
	}
}

func TestContextEntryForReadChecksToolBeforeDecode(t *testing.T) {
	t.Parallel()
	unit := graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-1"}
	for _, ref := range []objectcontext.Ref{objectcontext.UnitRef(unit), objectcontext.ResourceRef(unit, "web")} {
		row := rowOf("output", "{", "")
		row.Tool = "pulumi"
		_, hidden, err := codec.ContextEntryForRead(ref, row)
		if err != nil || !hidden {
			t.Errorf("%s: foreign row visible or decoded: %v", ref.Kind, err)
		}
		row.Tool = unit.Tool
		if _, _, err = codec.ContextEntryForRead(ref, row); err == nil {
			t.Errorf("%s: want decode error for matching tool", ref.Kind)
		}
	}
}
