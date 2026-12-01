package releasecheck_test

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/registry/releasecheck"
	"opendustpan.org/opendustpan/pkg/registry"
)

const (
	pluginVersion = "1.2.3"
	pluginLinux   = "pulumi-resource-aws-extra-v1.2.3-linux-amd64.tar.gz"
	pluginDarwin  = "pulumi-resource-aws-extra-v1.2.3-darwin-arm64.tar.gz"
	pluginSums    = "pulumi-resource-aws-extra-v1.2.3_SHA256SUMS"
	// pluginNameForm is the archive name that a refusal names.
	pluginNameForm = "pulumi-resource-aws-extra-v1.2.3-<os>-<arch>.tar.gz"
)

func pluginAddr() registry.Address {
	return registry.Address{Namespace: "acme", Kind: registry.KindPlugin, Name: "aws-extra", System: ""}
}

func pluginSet() releasecheck.Set {
	return releasecheck.Set{
		Sums:      releasecheck.File{Name: pluginSums, SHA256: hashC, Size: 10},
		Signature: releasecheck.File{Name: pluginSums + ".sig", SHA256: hashC, Size: 10},
		Archives: []releasecheck.File{
			{Name: pluginLinux, SHA256: hashA, Size: 5},
			{Name: pluginDarwin, SHA256: hashB, Size: 6},
		},
	}
}

func pluginSumsMap() map[string]string {
	return map[string]string{pluginLinux: hashA, pluginDarwin: hashB}
}

func TestCheckPluginAccepts(t *testing.T) {
	t.Parallel()

	rel, err := releasecheck.CheckPlugin(pluginAddr(), pluginVersion, pluginSet(), pluginSumsMap())
	if err != nil {
		t.Fatalf("CheckPlugin: %v", err)
	}

	if rel.SumsFile != pluginSums || rel.SignatureFile != pluginSums+".sig" || len(rel.Archives) != 2 {
		t.Fatalf("release = %+v", rel)
	}

	got := map[string]string{}
	for _, a := range rel.Archives {
		got[a.FileName] = a.Platform

		if a.H1 != "" {
			t.Errorf("archive %s has the H1 %q, want none", a.FileName, a.H1)
		}
	}

	if want := map[string]string{pluginLinux: "linux_amd64", pluginDarwin: "darwin_arm64"}; !maps.Equal(got, want) {
		t.Fatalf("platforms = %v, want %v", got, want)
	}
}

// TestCheckPluginRefuses names the guard that each row covers: the row fails
// when its guard is removed from CheckPlugin.
func TestCheckPluginRefuses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		guard  string
		mutate func(set *releasecheck.Set, sums map[string]string, addr *registry.Address, version *string)
		text   string
	}{
		{
			name: "address of a provider", guard: "kind of the address",
			mutate: func(_ *releasecheck.Set, _ map[string]string, a *registry.Address, _ *string) {
				a.Kind = registry.KindProvider
			},
			text: "not a plugin",
		},
		{
			name: "bad version", guard: "version check",
			mutate: func(_ *releasecheck.Set, _ map[string]string, _ *registry.Address, v *string) { *v = "1.2" },
			text:   "version",
		},
		{
			name: "sums file of a provider", guard: "checksums file name",
			mutate: func(s *releasecheck.Set, _ map[string]string, _ *registry.Address, _ *string) {
				s.Sums.Name = "terraform-provider-aws-extra_1.2.3_SHA256SUMS"
			},
			text: pluginSums,
		},
		{
			name: "signature file with another name", guard: "signature file name",
			mutate: func(s *releasecheck.Set, _ map[string]string, _ *registry.Address, _ *string) {
				s.Signature.Name = pluginSums + ".asc"
			},
			text: pluginSums + ".sig",
		},
		{
			name: "no archive", guard: "archive count",
			mutate: func(s *releasecheck.Set, _ map[string]string, _ *registry.Address, _ *string) { s.Archives = nil },
			text:   "no archive",
		},
		{
			name: "line without an archive", guard: "lines against files",
			mutate: func(_ *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				m["pulumi-resource-aws-extra-v1.2.3-linux-arm64.tar.gz"] = hashA
			},
			text: "not in the upload",
		},
		{
			name: "archive without a line", guard: "lines against files",
			mutate: func(_ *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				delete(m, pluginDarwin)
			},
			text: "no line",
		},
		{
			name: "archive with the sums file name", guard: "reserved names",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				s.Archives[0].Name = s.Sums.Name
				m[s.Sums.Name] = hashA
			},
			text: "name of the checksums file",
		},
		{
			name: "repeated archive name", guard: "repeated names",
			mutate: func(s *releasecheck.Set, _ map[string]string, _ *registry.Address, _ *string) {
				s.Archives[1] = s.Archives[0]
			},
			text: "repeats",
		},
		{
			name: "bad hash", guard: "archive hash",
			mutate: func(s *releasecheck.Set, _ map[string]string, _ *registry.Address, _ *string) {
				s.Archives[0].SHA256 = hashC
			},
			text: "is not the SHA-256 in the checksums file",
		},
		{
			name: "zip archive", guard: "archive name",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-aws-extra-v1.2.3-linux-amd64.zip")
			},
			text: pluginNameForm,
		},
		{
			name: "provider archive name", guard: "archive name",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "terraform-provider-aws-extra_1.2.3_linux_amd64.zip")
			},
			text: pluginNameForm,
		},
		{
			name: "archive of another plugin", guard: "name in the archive name",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-other-v1.2.3-linux-amd64.tar.gz")
			},
			text: "aws-extra",
		},
		{
			name: "archive of another version", guard: "version in the archive name",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-aws-extra-v1.2.4-linux-amd64.tar.gz")
			},
			text: "1.2.3",
		},
		{
			name: "platform with an underscore", guard: "platform form",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-aws-extra-v1.2.3-linux_amd64.tar.gz")
			},
			text: pluginNameForm,
		},
		{
			name: "platform with an upper case letter", guard: "platform form",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-aws-extra-v1.2.3-Linux-amd64.tar.gz")
			},
			text: pluginNameForm,
		},
		{
			name: "platform with three parts", guard: "platform form",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-aws-extra-v1.2.3-linux-amd64-v2.tar.gz")
			},
			text: pluginNameForm,
		},
		{
			// Only the prefix check refuses this name: the rest of the name is a
			// valid platform tail.
			name: "name with no plugin prefix", guard: "archive name prefix",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "linux-amd64.tar.gz")
			},
			text: pluginNameForm,
		},
		{
			name: "text after the extension", guard: "archive name",
			mutate: func(s *releasecheck.Set, m map[string]string, _ *registry.Address, _ *string) {
				renameArchive(s, m, "pulumi-resource-aws-extra-v1.2.3-linux-amd64.tar.gz.bak")
			},
			text: pluginNameForm,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name+" ("+tc.guard+")", func(t *testing.T) {
			t.Parallel()

			set, sums, addr, version := pluginSet(), pluginSumsMap(), pluginAddr(), pluginVersion
			set.Archives = append([]releasecheck.File(nil), set.Archives...)
			tc.mutate(&set, sums, &addr, &version)

			_, err := releasecheck.CheckPlugin(addr, version, set, sums)
			if !errors.Is(err, releasecheck.ErrRefused) {
				t.Fatalf("CheckPlugin = %v, want ErrRefused", err)
			}

			if !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("CheckPlugin text = %q, want it to name %q", err, tc.text)
			}
		})
	}
}

// renameArchive gives the first archive of set the name name, with the same
// hash in the checksums.
func renameArchive(set *releasecheck.Set, sums map[string]string, name string) {
	delete(sums, set.Archives[0].Name)
	set.Archives[0].Name = name
	sums[name] = set.Archives[0].SHA256
}

// TestCheckPluginRefusesOtherKinds proves that a module address and a
// provider address are refused, so a set of another kind never becomes a
// plugin release.
func TestCheckPluginRefusesOtherKinds(t *testing.T) {
	t.Parallel()

	for _, kind := range []registry.Kind{registry.KindProvider, registry.KindModule, ""} {
		a := pluginAddr()
		a.Kind = kind

		// A module and a provider address with a system pass the address check, so
		// only the kind check refuses them.
		if kind == registry.KindModule || kind == registry.KindProvider {
			a.System = "aws"
		}

		_, err := releasecheck.CheckPlugin(a, pluginVersion, pluginSet(), pluginSumsMap())
		if !errors.Is(err, releasecheck.ErrRefused) {
			t.Errorf("CheckPlugin(kind %q) = %v, want ErrRefused", kind, err)
		}
	}
}

// TestCheckPluginArchive_RefusesEmptyHashWithNoLine proves the hash check of one
// archive alone: an archive with an empty SHA-256 and no line in the checksums
// file is refused, and the same archive with its line and its hash is accepted.
// It fails when the check treats a missing line as the empty hash.
func TestCheckPluginArchive_RefusesEmptyHashWithNoLine(t *testing.T) {
	t.Parallel()

	noHash := releasecheck.File{Name: pluginLinux, SHA256: "", Size: 5}

	_, err := releasecheck.CheckPluginArchiveForTest(pluginAddr(), pluginVersion, noHash, map[string]string{})
	const hashText = "is not the SHA-256 in the checksums file"

	if !errors.Is(err, releasecheck.ErrRefused) || !strings.Contains(err.Error(), hashText) {
		t.Fatalf("archive with an empty hash and no line = %v, want a refusal of the hash", err)
	}

	good := releasecheck.File{Name: pluginLinux, SHA256: hashA, Size: 5}

	platform, err := releasecheck.CheckPluginArchiveForTest(pluginAddr(), pluginVersion, good, pluginSumsMap())
	if err != nil || platform != "linux_amd64" {
		t.Fatalf("archive with its line = %q, %v, want linux_amd64 and no error", platform, err)
	}
}
