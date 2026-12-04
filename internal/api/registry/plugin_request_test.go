package registry_test

import (
	"errors"
	"strings"
	"testing"

	apiregistry "opendustpan.org/opendustpan/internal/api/registry"
	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// pluginFile returns the file name of a plugin archive from its parts.
func pluginFile(name, version, osName, arch string) string {
	return "pulumi-resource-" + name + "-v" + version + "-" + osName + "-" + arch + ".tar.gz"
}

// TestPluginRequestOf_Allowlists sends hostile file names straight to the
// parser of the download route, as if the service check (validPluginRequest)
// and the store did not exist. The parser gives a request with no name for each
// name that is outside an allowlist. It fails when an allowlist of the parser is
// removed, also when the service refuses the same input.
func TestPluginRequestOf_Allowlists(t *testing.T) {
	t.Parallel()

	ns := namespace.Name("acme")

	valid := pluginFile("aws-extra", "1.2.3", "linux", "amd64")
	want := service.PluginRequest{Namespace: ns, Name: "aws-extra", Version: "1.2.3", OS: "linux", Arch: "amd64"}

	if got := apiregistry.ParsePluginFile(ns, valid); got != want {
		t.Fatalf("PluginRequestOf(%q) = %+v, want %+v", valid, got, want)
	}

	none := service.PluginRequest{Namespace: ns, Name: "", Version: "", OS: "", Arch: ""}
	long := strings.Repeat("a", 33)

	tests := []struct{ name, file string }{
		{"guard: name allowlist, upper case name", pluginFile("AwsExtra", "1.2.3", "linux", "amd64")},
		{"guard: name allowlist, separator in name", pluginFile("aws/extra", "1.2.3", "linux", "amd64")},
		{"guard: name allowlist, path in name", pluginFile("../aws", "1.2.3", "linux", "amd64")},
		{"guard: name allowlist, NUL byte in name", pluginFile("aws\x00extra", "1.2.3", "linux", "amd64")},
		{"guard: name allowlist, empty name", pluginFile("", "1.2.3", "linux", "amd64")},
		{"guard: version allowlist, build metadata", pluginFile("aws-extra", "1.2.3+evil", "linux", "amd64")},
		{"guard: version allowlist, not a version", pluginFile("aws-extra", "latest", "linux", "amd64")},
		{"guard: platform allowlist, OS of 33 bytes", pluginFile("aws-extra", "1.2.3", long, "amd64")},
		{"guard: platform allowlist, arch of 33 bytes", pluginFile("aws-extra", "1.2.3", "linux", long)},
		{"guard: platform allowlist, upper case OS", pluginFile("aws-extra", "1.2.3", "Linux", "amd64")},
		{"guard: platform allowlist, separator in OS", pluginFile("aws-extra", "1.2.3", "li/nux", "amd64")},
		{"guard: platform allowlist, NUL byte in arch", pluginFile("aws-extra", "1.2.3", "linux", "amd\x0064")},
		{"guard: platform allowlist, empty arch", pluginFile("aws-extra", "1.2.3", "linux", "")},
		{"guard: platform allowlist, empty OS", pluginFile("aws-extra", "1.2.3", "", "amd64")},
		{"guard: file shape, no prefix", "aws-extra-v1.2.3-linux-amd64.tar.gz"},
		{"guard: file shape, no suffix", "pulumi-resource-aws-extra-v1.2.3-linux-amd64.zip"},
		{"guard: dash parts, one part only", "pulumi-resource-x.tar.gz"},
		{"guard: dash parts, empty body", "pulumi-resource-.tar.gz"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := apiregistry.ParsePluginFile(ns, tt.file); got != none {
				t.Errorf("PluginRequestOf(%q) = %+v, want a request with no name", tt.file, got)
			}
		})
	}
}

// TestPluginFileInBound proves the length bound of the download file name
// alone: 255 bytes pass and 256 bytes do not. It fails when the bound is removed
// from pluginFileInBound.
func TestPluginFileInBound(t *testing.T) {
	t.Parallel()

	ns := namespace.Name("acme")
	none := service.PluginRequest{Namespace: ns, Name: "", Version: "", OS: "", Arch: ""}

	t.Run("the bound function accepts 255 bytes and refuses 256", func(t *testing.T) {
		t.Parallel()

		for size, want := range map[int]bool{219: true, 255: true, 256: false, 10000: false} {
			if got := apiregistry.PluginFileLengthAllowed(strings.Repeat("a", size)); got != want {
				t.Errorf("PluginFileLengthAllowed(%d bytes) = %t, want %t", size, got, want)
			}
		}
	})

	// The longest valid archive name is 219 bytes, so the allowlists refuse each
	// name over the bound too. This row calls the bound in front of a parser that
	// accepts every text, so only the call of the bound can refuse the long name.
	// It fails when the call of the bound is removed.
	t.Run("guard: the call of the bound refuses a file over the bound before the parse", func(t *testing.T) {
		t.Parallel()

		accept := service.PluginRequest{Namespace: ns, Name: "aws-extra", Version: "1.2.3", OS: "linux", Arch: "amd64"}
		calls := 0
		parse := func(namespace.Name, string) service.PluginRequest {
			calls++

			return accept
		}

		if got := apiregistry.ParsePluginFileBounded(ns, strings.Repeat("a", 256), parse); got != none || calls != 0 {
			t.Errorf("bounded parse of 256 bytes = %+v with %d parse calls, want a request with no name and 0 calls",
				got, calls)
		}

		if got := apiregistry.ParsePluginFileBounded(ns, strings.Repeat("a", 255), parse); got != accept || calls != 1 {
			t.Errorf("bounded parse of 255 bytes = %+v with %d parse calls, want the parsed request and 1 call",
				got, calls)
		}
	})

	t.Run("the parser refuses a file over the bound", func(t *testing.T) {
		t.Parallel()

		file := pluginFile("aws-extra", "1.2.3", "linux", "amd64") + strings.Repeat("a", 300)

		if got := apiregistry.ParsePluginFile(ns, file); got != none {
			t.Errorf("PluginRequestOf(%d bytes) = %+v, want a request with no name", len(file), got)
		}
	})
}

// emptyPluginRequest is a plugin request with no field set.
func emptyPluginRequest() service.PluginRequest {
	return service.PluginRequest{Namespace: "", Name: "", Version: "", OS: "", Arch: ""}
}

// TestPluginReleaseAnswer_RefusesOtherResult sends a result that is not a
// registry.Release straight to the answer of a plugin publish, as if the
// service and the route did not exist. The answer fails closed with errResult
// and no body. It fails when the type guard is removed.
func TestPluginReleaseAnswer_RefusesOtherResult(t *testing.T) {
	t.Parallel()

	answer := apiregistry.AnswerOfPluginPublish()

	for name, result := range map[string]any{
		"nil": nil, "a string": "release", "a pointer to a number": new(int), "a service request": emptyPluginRequest(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := answer(result)
			if !errors.Is(err, apiregistry.ErrResult) {
				t.Fatalf("answer(%T) error = %v, want errResult", result, err)
			}

			if got.Body != nil || got.Status != 0 {
				t.Fatalf("answer(%T) = %+v, want no answer", result, got)
			}
		})
	}
}

// TestPluginNotFound_RefusesEmptyName sends a request with no name straight to
// the 404 of a plugin. The answer is errNoPluginName, which holds no plugin,
// version or platform text. It fails when the empty name guard is removed.
func TestPluginNotFound_RefusesEmptyName(t *testing.T) {
	t.Parallel()

	err := apiregistry.NotFoundOfPlugin(emptyPluginRequest())
	if !errors.Is(err, apiregistry.ErrNoPluginName) {
		t.Fatalf("NotFoundOfPlugin(empty) = %v, want errNoPluginName", err)
	}

	if !strings.Contains(err.Error(), "no plugin archive has this name") ||
		strings.Contains(err.Error(), "is not published") {
		t.Fatalf("404 text = %q, want the fixed text for a name that is not valid", err.Error())
	}

	named := service.PluginRequest{Namespace: "acme", Name: "aws-extra", Version: "1.2.3", OS: "linux", Arch: "amd64"}
	if got := apiregistry.NotFoundOfPlugin(named); errors.Is(got, apiregistry.ErrNoPluginName) {
		t.Fatalf("NotFoundOfPlugin(named) = %v, want the not-published text", got)
	}
}
