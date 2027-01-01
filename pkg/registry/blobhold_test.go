package registry_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	holdNamespace = namespace.ID("ns-aaaaaaaaaaaaaaaaaaaa")
	otherOwner    = namespace.ID("ns-bbbbbbbbbbbbbbbbbbbb")
	holdToken     = "abcdefghij0123456789"
)

func TestNewBlobHold(t *testing.T) {
	t.Parallel()

	a, b := strings.Repeat("a", registry.SHA256Length), strings.Repeat("b", registry.SHA256Length)

	hold, err := registry.NewBlobHold([]string{b, a, b})
	if err != nil {
		t.Fatalf("NewBlobHold: %v", err)
	}

	if got := hold.Hashes(); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("Hashes = %v, want each hash one time, in order", got)
	}

	second, err := registry.NewBlobHold([]string{a})
	if err != nil {
		t.Fatalf("NewBlobHold: %v", err)
	}

	if hold.Holder() == "" || hold.Holder() == second.Holder() {
		t.Fatalf("holders %q and %q, want two IDs", hold.Holder(), second.Holder())
	}

	for _, bad := range [][]string{nil, {}, {""}, {a, "short"}, {strings.ToUpper(a)}, {a + "a"}, {a + "\n"}} {
		if _, err := registry.NewBlobHold(bad); !errors.Is(err, registry.ErrInvalid) {
			t.Errorf("NewBlobHold(%q) = %v, want ErrInvalid", bad, err)
		}
	}
}

// TestParseSweepKey sends keys that a hostile or damaged blob store can list.
// Only a staged upload and a content blob of the namespace itself give a key.
func TestParseSweepKey(t *testing.T) {
	t.Parallel()

	sum := strings.Repeat("a", registry.SHA256Length)
	root := "namespaces/" + holdNamespace.String()

	for key, wantHash := range map[string]string{
		root + "/registry/sha256/" + sum:        sum,
		root + "/registry/staging/" + holdToken: "",
	} {
		got, err := registry.ParseSweepKey(holdNamespace, blob.Key(key))
		if err != nil {
			t.Fatalf("ParseSweepKey(%q): %v", key, err)
		}

		if got.Key() != blob.Key(key) || got.SHA256() != wantHash || got.Namespace() != holdNamespace {
			t.Fatalf("ParseSweepKey(%q) = %+v", key, got)
		}
	}

	other := "namespaces/" + otherOwner.String()

	for name, key := range map[string]string{
		"empty":                            "",
		"content of another namespace":     other + "/registry/sha256/" + sum,
		"staged file of another namespace": other + "/registry/staging/" + holdToken,
		"a prefix of the namespace ID":     root + "x/registry/sha256/" + sum,
		"no namespace":                     "registry/sha256/" + sum,
		"a state blob":                     root + "/state/sha256/" + sum,
		"a job blob":                       root + "/jobs/staging/" + holdToken,
		"a deeper content key":             root + "/registry/sha256/x/" + sum,
		"a deeper staging key":             root + "/registry/staging/x/" + holdToken,
		"a parent path":                    root + "/registry/staging/../sha256/" + sum,
		"a parent namespace path":          root + "/../" + otherOwner.String() + "/registry/sha256/" + sum,
		"an upper case hash":               root + "/registry/sha256/" + strings.ToUpper(sum),
		"a short hash":                     root + "/registry/sha256/" + sum[1:],
		"a temporary file":                 root + "/registry/sha256/" + sum + ".tmp",
		"a content name in staging/":       root + "/registry/staging/" + sum + "." + holdToken,
		"the directory":                    root + "/registry/sha256/",
		"a line end":                       root + "/registry/sha256/" + sum + "\n",
	} {
		if got, err := registry.ParseSweepKey(holdNamespace, blob.Key(key)); !errors.Is(err, registry.ErrInvalid) {
			t.Errorf("%s: ParseSweepKey = %+v, %v, want ErrInvalid", name, got, err)
		}
	}

	if _, err := registry.ParseSweepKey("", blob.Key("namespaces//registry/sha256/"+sum)); err == nil {
		t.Error("ParseSweepKey of an empty namespace = nil, want an error")
	}
}

func TestBlobDeleteValidate(t *testing.T) {
	t.Parallel()

	var none durable.Claim

	for name, d := range map[string]registry.BlobDelete{
		"the zero value": {},
		"a zero key":     registry.NewBlobDelete(registry.SweepKey{}, none),
	} {
		if err := d.Validate(); !errors.Is(err, registry.ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
}

// TestLastSweepKey proves that the end of a namespace is a place of the walk,
// after each key of the namespace and before the next namespace.
func TestLastSweepKey(t *testing.T) {
	t.Parallel()

	const id = namespace.ID("ns-acme")

	end, err := registry.LastSweepKey(id)
	if err != nil {
		t.Fatalf("LastSweepKey: %v", err)
	}

	place, err := registry.ParseSweepCursor(end)
	if err != nil || place.Namespace() != id {
		t.Errorf("ParseSweepCursor(%s) = %v, %v, want a place of %s", end, place, err, id)
	}

	content, err := registry.BlobKey(id, strings.Repeat("f", registry.SHA256Length))
	if err != nil {
		t.Fatalf("BlobKey: %v", err)
	}

	staged, err := registry.StagingKey(id, strings.Repeat("z", 63))
	if err != nil {
		t.Fatalf("StagingKey: %v", err)
	}

	next, err := registry.SweepDirs("ns-acmf")
	if err != nil {
		t.Fatalf("SweepDirs: %v", err)
	}

	if end <= content || end <= staged || end.String() >= next[0] {
		t.Errorf("LastSweepKey = %s, want the last key of the namespace", end)
	}

	if _, err := registry.StagingKey(id, strings.Repeat("z", 65)); !errors.Is(err, registry.ErrInvalid) {
		t.Errorf("a longer upload ID = %v, want ErrInvalid", err)
	}

	if _, err := registry.LastSweepKey("../acme"); !errors.Is(err, registry.ErrInvalid) {
		t.Errorf("LastSweepKey of a damaged ID = %v, want ErrInvalid", err)
	}
}
