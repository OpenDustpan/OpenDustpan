package registry_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	pluginName    = "aws-extra"
	pluginVersion = "1.2.3"
)

// pluginRelease returns a valid release of the kind plugin: one archive for
// each of two platforms, a checksums file, a signature file and a fingerprint.
func pluginRelease() registry.Release {
	return registry.Release{
		State:           registry.Published,
		Address:         addr(registry.KindPlugin, pluginName, ""),
		Version:         pluginVersion,
		SumsFile:        "pulumi-resource-aws-extra-v1.2.3_SHA256SUMS",
		SumsSHA256:      sum,
		SignatureFile:   "pulumi-resource-aws-extra-v1.2.3_SHA256SUMS.sig",
		SignatureSHA256: sum,
		KeyFingerprint:  strings.Repeat("CD", 20),
		Protocols:       nil,
		PublishedBy:     "user-1",
		PublishedAt:     time.UnixMilli(1_800_000_000_000).UTC(),
		Archives: []registry.Archive{
			{
				Platform: "linux_amd64",
				FileName: "pulumi-resource-aws-extra-v1.2.3-linux-amd64.tar.gz",
				SHA256:   sum, Size: 10, H1: "",
			},
			{
				Platform: "darwin_arm64",
				FileName: "pulumi-resource-aws-extra-v1.2.3-darwin-arm64.tar.gz",
				SHA256:   sum, Size: 10, H1: "",
			},
		},
		Files: nil,
	}
}

// TestPluginKind_AddressAndRelease checks the address rules and the release
// rules of the kind plugin. Each row names the guard that it covers: a row
// fails when its guard is removed from pkg/registry/registry.go.
func TestPluginKind_AddressAndRelease(t *testing.T) {
	t.Parallel()

	t.Run("address", testPluginAddress)
	t.Run("label and key", testPluginLabelAndKey)
	t.Run("names", testPluginNames)
	t.Run("valid release", func(t *testing.T) {
		t.Parallel()

		if err := pluginRelease().Validate(); err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
	})
	t.Run("release", testPluginReleaseRules)
}

func testPluginAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		guard string
		addr  registry.Address
		ok    bool
	}{
		{"registry-safe name, empty system", "kind allowlist", addr(registry.KindPlugin, "aws-extra", ""), true},
		{"digits in name", "kind allowlist", addr(registry.KindPlugin, "x9", ""), true},
		{"a system", "plugin has no system", addr(registry.KindPlugin, "aws-extra", "aws"), false},
		{"upper case name", "name subset", addr(registry.KindPlugin, "Aws", ""), false},
		{"leading dash", "name subset", addr(registry.KindPlugin, "-aws", ""), false},
		{"trailing dash", "name subset", addr(registry.KindPlugin, "aws-", ""), false},
		{"double dash", "name subset", addr(registry.KindPlugin, "a--b", ""), false},
		{"underscore", "name subset", addr(registry.KindPlugin, "a_b", ""), false},
		{"dot", "name subset", addr(registry.KindPlugin, "a.b", ""), false},
		{"path segment", "name subset", addr(registry.KindPlugin, "../x", ""), false},
		{"newline", "name subset", addr(registry.KindPlugin, "a\nb", ""), false},
		{"empty name", "name subset", addr(registry.KindPlugin, "", ""), false},
		{"too long", "name subset", addr(registry.KindPlugin, strings.Repeat("a", 65), ""), false},
		{"unknown kind", "kind allowlist", addr("pulumi", "aws", ""), false},
		{
			"namespace outside the subset", "namespace subset",
			registry.Address{Namespace: "Acme", Kind: registry.KindPlugin, Name: "aws", System: ""},
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name+" ("+tt.guard+")", func(t *testing.T) {
			t.Parallel()

			err := tt.addr.Validate()
			if tt.ok && err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}

			if !tt.ok && !errors.Is(err, registry.ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}
}

func testPluginLabelAndKey(t *testing.T) {
	t.Parallel()

	a := addr(registry.KindPlugin, pluginName, "")
	if got := a.Label(); got != "plugin/aws-extra" {
		t.Fatalf("Label() = %q, want plugin/aws-extra", got)
	}

	if got := registry.AddressKey(a); got != pluginName {
		t.Fatalf("AddressKey() = %q, want %q", got, pluginName)
	}
}

func testPluginNames(t *testing.T) {
	t.Parallel()

	sums := registry.PluginSumsName(pluginName, pluginVersion)
	if sums != "pulumi-resource-aws-extra-v1.2.3_SHA256SUMS" {
		t.Fatalf("PluginSumsName() = %q", sums)
	}

	sig := registry.PluginSignatureName(pluginName, pluginVersion)
	if sig != "pulumi-resource-aws-extra-v1.2.3_SHA256SUMS.sig" {
		t.Fatalf("PluginSignatureName() = %q", sig)
	}

	archive := registry.PluginArchiveName(pluginName, pluginVersion, "linux_amd64")
	if archive != "pulumi-resource-aws-extra-v1.2.3-linux-amd64.tar.gz" {
		t.Fatalf("PluginArchiveName() = %q", archive)
	}
}

// pluginReleaseCase is a change to a valid plugin release that the release
// rules refuse, and the guard that refuses it.
type pluginReleaseCase struct {
	name   string
	guard  string
	mutate func(r *registry.Release)
}

func pluginReleaseCases() []pluginReleaseCase {
	return []pluginReleaseCase{
		{"protocols", "plugin has no protocols", func(r *registry.Release) { r.Protocols = []string{"5.0"} }},
		{"no signature file", "signature fields required", func(r *registry.Release) { r.SignatureFile = "" }},
		{"no signature hash", "signature fields required", func(r *registry.Release) { r.SignatureSHA256 = "" }},
		{"no key fingerprint", "signature fields required", func(r *registry.Release) { r.KeyFingerprint = "" }},
		{"no checksums file", "checksums file required", func(r *registry.Release) { r.SumsFile = "" }},
		{"no checksums hash", "checksums file required", func(r *registry.Release) { r.SumsSHA256 = "" }},
		{
			"checksums file of a provider", "checksums file name",
			func(r *registry.Release) { r.SumsFile = "terraform-provider-aws-extra_1.2.3_SHA256SUMS" },
		},
		{
			"signature file of a provider", "signature file name",
			func(r *registry.Release) { r.SignatureFile = "terraform-provider-aws-extra_1.2.3_SHA256SUMS.sig" },
		},
		{
			"checksums file of another version", "checksums file name",
			func(r *registry.Release) { r.SumsFile = "pulumi-resource-aws-extra-v9.9.9_SHA256SUMS" },
		},
		{
			"archive named as the checksums file", "archive file name",
			func(r *registry.Release) { r.Archives[1].FileName = r.SumsFile },
		},
		{
			"archive named as the signature file", "archive file name",
			func(r *registry.Release) { r.Archives[1].FileName = r.SignatureFile },
		},
		{
			"zip archive", "archive file name",
			func(r *registry.Release) {
				r.Archives[0].FileName = "pulumi-resource-aws-extra-v1.2.3-linux-amd64.zip"
			},
		},
		{
			"provider archive name", "archive file name",
			func(r *registry.Release) {
				r.Archives[0].FileName = "terraform-provider-aws-extra_1.2.3_linux_amd64.zip"
			},
		},
		{
			"archive of another plugin", "archive file name",
			func(r *registry.Release) {
				r.Archives[0].FileName = "pulumi-resource-other-v1.2.3-linux-amd64.tar.gz"
			},
		},
		{
			"archive of another version", "archive file name",
			func(r *registry.Release) {
				r.Archives[0].FileName = "pulumi-resource-aws-extra-v1.2.4-linux-amd64.tar.gz"
			},
		},
		{
			"archive name with another platform", "archive name matches platform",
			func(r *registry.Release) {
				r.Archives[0].FileName = "pulumi-resource-aws-extra-v1.2.3-linux-arm64.tar.gz"
			},
		},
		{
			"extra text after the platform", "archive file name",
			func(r *registry.Release) {
				r.Archives[0].FileName = "pulumi-resource-aws-extra-v1.2.3-linux-amd64.tar.gz.bak"
			},
		},
		{"no platform", "platform required", func(r *registry.Release) { r.Archives[0].Platform = "" }},
		{
			"platform without arch",
			"platform required",
			func(r *registry.Release) { r.Archives[0].Platform = "linux" },
		},
		{
			// The file name matches the platform, so only the platform allowlist
			// refuses this archive.
			"uppercase platform with a matching name", "platform allowlist",
			func(r *registry.Release) {
				r.Archives[0].Platform = "Linux_amd64"
				r.Archives[0].FileName = registry.PluginArchiveName(r.Address.Name, r.Version, "Linux_amd64")
			},
		},
		{
			"repeated archive", "archive name and platform unique",
			func(r *registry.Release) { r.Archives[1] = r.Archives[0] },
		},
		{
			"archive with the checksums file name", "reserved name",
			func(r *registry.Release) { r.Archives[0].FileName = r.SumsFile },
		},
		{
			"an H1 digest", "plugin has no H1",
			func(r *registry.Release) { r.Archives[0].H1 = storedH1 },
		},
		{"no archive", "archive count", func(r *registry.Release) { r.Archives = nil }},
		{"zero size", "archive size", func(r *registry.Release) { r.Archives[0].Size = 0 }},
		{"bad archive hash", "archive hash", func(r *registry.Release) { r.Archives[0].SHA256 = "xyz" }},
		{
			"signature file is the checksums file", "signature file name",
			func(r *registry.Release) { r.SignatureFile = r.SumsFile },
		},
	}
}

func testPluginReleaseRules(t *testing.T) {
	t.Parallel()

	for _, tt := range pluginReleaseCases() {
		t.Run(tt.name+" ("+tt.guard+")", func(t *testing.T) {
			t.Parallel()

			rel := pluginRelease()
			rel.Archives = append([]registry.Archive(nil), rel.Archives...)
			tt.mutate(&rel)

			if err := rel.Validate(); !errors.Is(err, registry.ErrInvalid) {
				t.Fatalf("Validate() = %v, want ErrInvalid", err)
			}
		})
	}

	t.Run("refused archive name names the expected name", func(t *testing.T) {
		t.Parallel()

		rel := pluginRelease()
		rel.Archives = append([]registry.Archive(nil), rel.Archives...)
		rel.Archives[0].FileName = "pulumi-resource-aws-extra-v1.2.4-linux-amd64.tar.gz"

		want := registry.PluginArchiveName(pluginName, pluginVersion, rel.Archives[0].Platform)

		err := rel.Validate()
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("Validate() = %v, want ErrInvalid", err)
		}

		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Validate() = %q, want the expected archive name %q", err, want)
		}
	})
}

// claimSecond claims the first archive of pluginRelease, as validatePlugin does,
// and returns the result of the claim of the second archive after mutate
// changed it.
func claimSecond(t *testing.T, mutate func(rel *registry.Release, second *registry.Archive)) error {
	t.Helper()

	rel := pluginRelease()
	names := map[string]bool{rel.SumsFile: true, rel.SignatureFile: true}
	platforms := map[string]bool{}

	if err := registry.ClaimArchiveForTest(names, platforms, rel.Archives[0]); err != nil {
		t.Fatalf("ClaimArchive(first archive) = %v, want nil", err)
	}

	second := rel.Archives[1]
	mutate(&rel, &second)

	return registry.ClaimArchiveForTest(names, platforms, second)
}

// TestPluginRelease_RepeatedNameRefused proves the name check of a release alone:
// an archive that repeats a name with a platform that is new, and an archive
// with the name of the checksums file, are refused. It fails when the name check
// is removed.
func TestPluginRelease_RepeatedNameRefused(t *testing.T) {
	t.Parallel()

	t.Run("guard: a repeated name with a new platform", func(t *testing.T) {
		t.Parallel()

		err := claimSecond(t, func(rel *registry.Release, second *registry.Archive) {
			second.FileName = rel.Archives[0].FileName
		})
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("ClaimArchive = %v, want ErrInvalid", err)
		}
	})

	t.Run("guard: the name of the checksums file", func(t *testing.T) {
		t.Parallel()

		err := claimSecond(t, func(rel *registry.Release, second *registry.Archive) {
			second.FileName = rel.SumsFile
		})
		if !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("ClaimArchive = %v, want ErrInvalid", err)
		}
	})

	t.Run("a new name and a new platform is accepted", func(t *testing.T) {
		t.Parallel()

		err := claimSecond(t, func(*registry.Release, *registry.Archive) {})
		if err != nil {
			t.Fatalf("ClaimArchive = %v, want nil", err)
		}
	})
}

// TestPluginRelease_RepeatedPlatformRefused proves the platform check of a
// release alone: an archive that repeats a platform with a name that is new is
// refused. It fails when the platform check is removed.
func TestPluginRelease_RepeatedPlatformRefused(t *testing.T) {
	t.Parallel()

	err := claimSecond(t, func(rel *registry.Release, second *registry.Archive) {
		second.Platform = rel.Archives[0].Platform
	})
	if !errors.Is(err, registry.ErrInvalid) {
		t.Fatalf("ClaimArchive = %v, want ErrInvalid", err)
	}
}

// TestRelease_UnknownKindRefused sends a kind with no release rules straight to
// the kind dispatch of Release.Validate, as if Address.Validate did not exist.
// It fails when the default branch is removed.
func TestRelease_UnknownKindRefused(t *testing.T) {
	t.Parallel()

	for _, kind := range []registry.Kind{"pulumi", "", "Provider"} {
		if err := registry.ValidateKindForTest(kind); !errors.Is(err, registry.ErrInvalid) {
			t.Errorf("kind %q: dispatch = %v, want ErrInvalid", kind, err)
		}
	}
}

// TestPluginRelease_ClaimSeedRefusesReservedNames proves the seed of the claim
// alone: with the seed that validatePlugin builds, an archive that has the name
// of the checksums file or of the signature file is refused by claimArchive, and
// an archive with another name is accepted. It fails when the seed does not hold
// those two names.
func TestPluginRelease_ClaimSeedRefusesReservedNames(t *testing.T) {
	t.Parallel()

	rel := pluginRelease()

	for _, name := range []string{rel.SumsFile, rel.SignatureFile} {
		second := rel.Archives[1]
		second.FileName = name

		seed := registry.PluginClaimSeedForTest(rel)
		if err := registry.ClaimArchiveForTest(seed, map[string]bool{}, second); !errors.Is(err, registry.ErrInvalid) {
			t.Fatalf("claim of the name %q = %v, want ErrInvalid", name, err)
		}
	}

	seed := registry.PluginClaimSeedForTest(rel)
	if err := registry.ClaimArchiveForTest(seed, map[string]bool{}, rel.Archives[1]); err != nil {
		t.Fatalf("claim of an archive name = %v, want nil", err)
	}
}
