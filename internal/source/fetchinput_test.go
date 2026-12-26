package source_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/source"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

func TestFetchInput(t *testing.T) {
	t.Parallel()

	good := source.FetchInput{NamespaceID: "ns-1", Snapshot: "src-00000000000000000000", Job: "job-1"}

	b, err := good.Encode()
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}

	if want := `{"namespaceID":"ns-1","snapshot":"src-00000000000000000000","job":"job-1"}`; string(b) != want {
		t.Errorf("Encode = %s, want %s", b, want)
	}

	if got, decodeErr := source.DecodeFetchInput(b); decodeErr != nil || got != good {
		t.Errorf("DecodeFetchInput = %+v, %v, want %+v", got, decodeErr, good)
	}

	for name, change := range map[string]func(in *source.FetchInput){
		"no namespace":   func(in *source.FetchInput) { in.NamespaceID = "" },
		"namespace path": func(in *source.FetchInput) { in.NamespaceID = "ns-1/../ns-2" },
		"a hostile ID":   func(in *source.FetchInput) { in.Snapshot = "src-1/../src-2" },
		"a hostile job":  func(in *source.FetchInput) { in.Job = "job-1\n" },
	} {
		in := good
		change(&in)

		if _, err = in.Encode(); !errors.Is(err, portsource.ErrInvalid) {
			t.Errorf("Encode of %s = %v, want ErrInvalid", name, err)
		}
	}
}
