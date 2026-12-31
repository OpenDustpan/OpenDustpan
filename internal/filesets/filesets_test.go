package filesets_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/filesets"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/secret"
)

const hash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func unit() history.Unit { return history.Unit{Namespace: "acme", Tool: "opentofu", ID: "ws-one"} }

func TestRefAndItemRoundTrip(t *testing.T) {
	t.Parallel()

	ref := filesets.Ref{Unit: unit(), Digest: "sha256:" + hash}

	got, err := filesets.RefOf(ref.Item())
	if err != nil || got != ref {
		t.Errorf("RefOf = %+v, %v, want %+v", got, err, ref)
	}
}

func TestRefOfRefusesAnotherItem(t *testing.T) {
	t.Parallel()

	for name, item := range map[string]history.ItemRef{
		"plan":       {Unit: unit(), Kind: secret.ItemKindPlan, Item: hash},
		"not a hash": {Unit: unit(), Kind: secret.ItemKindFileSet, Item: "abc"},
		"upper case": {Unit: unit(), Kind: secret.ItemKindFileSet, Item: strings.ToUpper(hash)},
		"no item":    {Unit: unit(), Kind: secret.ItemKindFileSet, Item: ""},
	} {
		if _, err := filesets.RefOf(item); !errors.Is(err, history.ErrInvalidItem) {
			t.Errorf("%s: %v, want ErrInvalidItem", name, err)
		}
	}
}

func TestBlobKey(t *testing.T) {
	t.Parallel()

	ref := filesets.Ref{Unit: unit(), Digest: "sha256:" + hash}
	attempt := filesets.NewAttempt()

	key, err := filesets.BlobKey(ref, attempt)
	if err != nil || key.String() != "file-sets/opentofu/ws-one/"+hash+"/"+attempt {
		t.Errorf("BlobKey = %q, %v", key, err)
	}

	for name, change := range map[string]func(*filesets.Ref, *string){
		"unit":           func(r *filesets.Ref, _ *string) { r.Unit.ID = "../ws-two" },
		"tool":           func(r *filesets.Ref, _ *string) { r.Unit.Tool = ".." },
		"digest":         func(r *filesets.Ref, _ *string) { r.Digest = "sha256:../../x" },
		"attempt":        func(_ *filesets.Ref, a *string) { *a = "tar-/../../x" },
		"digest, short":  func(r *filesets.Ref, _ *string) { r.Digest = "sha256:abc" },
		"attempt, parts": func(_ *filesets.Ref, a *string) { *a = "a/b" },
		"attempt, empty": func(_ *filesets.Ref, a *string) { *a = "" },
	} {
		badRef, badAttempt := ref, attempt
		change(&badRef, &badAttempt)

		if got, badErr := filesets.BlobKey(badRef, badAttempt); !errors.Is(badErr, filesets.ErrInvalid) || got != "" {
			t.Errorf("%s: BlobKey = %q, %v, want ErrInvalid", name, got, badErr)
		}
	}
}

func TestMissingDependencies(t *testing.T) {
	t.Parallel()

	var vault filesets.VaultConfig

	if _, err := filesets.NewVault(vault); !errors.Is(err, filesets.ErrInvalid) {
		t.Errorf("NewVault = %v, want ErrInvalid", err)
	}

	var purger filesets.PurgerConfig

	purger.Logger = slog.New(slog.DiscardHandler)

	if _, err := filesets.NewPurger(purger); !errors.Is(err, filesets.ErrInvalid) {
		t.Errorf("NewPurger = %v, want ErrInvalid", err)
	}
}
