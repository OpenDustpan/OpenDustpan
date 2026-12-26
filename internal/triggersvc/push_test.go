package triggersvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

const (
	pushConnection = "gitconn-0123456789abcdef0123456789abcdef"
	pushTarget     = "main"
)

// pushCase is one push, one trigger and the settings of its unit. The case of
// newPushCase matches.
type pushCase struct {
	push     triggersvc.Push
	trigger  trigger.Trigger
	settings *unitsettings.Settings
	fallback string
}

func newPushCase(t *testing.T) *pushCase {
	t.Helper()

	var s unitsettings.Settings

	s.Unit = pushUnit(t, "acme", "a")
	s.CodeLocation = unitsettings.CodeLocation{
		Connection: pushConnection, Repository: "acme/infra", Ref: pushTarget, Directory: "net",
	}

	return &pushCase{
		push: triggersvc.Push{
			Namespace:      "acme",
			Connection:     pushConnection,
			Host:           "github.com",
			Repository:     "acme/infra",
			Target:         pushTarget,
			SameRepository: true,
			Files:          changed("README.md", "net/main.tf"),
			FilesComplete:  true,
		},
		trigger: trigger.Trigger{
			ID:          "r1",
			Unit:        graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "a"},
			Kind:        trigger.KindReviewRequestPush,
			Frequency:   trigger.Frequency{Preset: "", Cron: ""},
			Source:      graph.Unit{Namespace: "", Tool: "", ID: ""},
			Enabled:     true,
			LastSaver:   "user:ada",
			RunAsID:     "",
			Paths:       trigger.StoredPaths(""),
			LastSaverID: "prn-user:ada",
		},
		settings: &s, fallback: "",
	}
}

// changed returns the changes of files with paths.
func changed(paths ...string) []forge.ChangedFile {
	out := make([]forge.ChangedFile, 0, len(paths))
	for _, p := range paths {
		out = append(out, forge.ChangedFile{Path: p, OldPath: "", Status: forge.FileModified})
	}

	return out
}

func pushUnit(t *testing.T, ns namespace.Name, id string) identity.Object {
	t.Helper()

	obj, err := identity.UnitObject("pulumi", ns, "web/prod")
	if err != nil {
		t.Fatalf("UnitObject: %v", err)
	}

	return obj.WithUnitID(id)
}

func (c *pushCase) setPaths(t *testing.T, patterns ...string) {
	t.Helper()

	p, err := trigger.NewPaths(patterns)
	if err != nil {
		t.Fatalf("NewPaths: %v", err)
	}

	c.trigger.Paths = p
}

func (c *pushCase) match() (triggersvc.PushMatch, error) {
	return triggersvc.MatchPush(&c.push, &c.trigger, c.settings, c.fallback)
}

func TestMatchPush(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		change func(*testing.T, *pushCase)
		want   triggersvc.PushMatch
	}{
		{"the working directory", func(*testing.T, *pushCase) {}, triggersvc.PushMatches},
		{"another directory", func(_ *testing.T, c *pushCase) { c.push.Files = changed("network/a.tf", "net.tf") }, triggersvc.PushOtherPaths},
		{"no file", func(_ *testing.T, c *pushCase) { c.push.Files = nil }, triggersvc.PushOtherPaths},
		{"a submodule at the directory", func(_ *testing.T, c *pushCase) { c.push.Files = changed("net") }, triggersvc.PushMatches},
		{"the root directory", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Directory, c.push.Files = "", changed("x")
		}, triggersvc.PushMatches},
		{"a directory with the text of a pattern", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Directory, c.push.Files = "n*t", changed("net/a.tf")
		}, triggersvc.PushOtherPaths},
		{"a directory that is a literal star", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Directory, c.push.Files = "n*t", changed("n*t/a.tf")
		}, triggersvc.PushMatches},
		{"own paths replace the directory", func(t *testing.T, c *pushCase) {
			t.Helper()
			c.setPaths(t, "modules/**")
		}, triggersvc.PushOtherPaths},
		{"own paths", func(t *testing.T, c *pushCase) {
			t.Helper()
			c.setPaths(t, "modules/**")
			c.push.Files = changed("modules/a/b.tf")
		}, triggersvc.PushMatches},
		{"a list that is not complete", func(_ *testing.T, c *pushCase) { c.push.Files, c.push.FilesComplete = nil, false }, triggersvc.PushPathsUnknown},
		{"a list that is not complete, with own paths", func(t *testing.T, c *pushCase) {
			t.Helper()
			c.setPaths(t, "modules/**")
			c.push.FilesComplete = false
		}, triggersvc.PushPathsUnknown},
		{"a file that left the directory", func(_ *testing.T, c *pushCase) {
			c.push.Files = []forge.ChangedFile{{Path: "a.tf", OldPath: "net/a.tf", Status: forge.FileRenamed}}
		}, triggersvc.PushMatches},
		{"a rename with no old name", func(_ *testing.T, c *pushCase) {
			c.push.Files = []forge.ChangedFile{{Path: "a.tf", OldPath: "", Status: forge.FileRenamed}}
		}, triggersvc.PushPathsUnknown},
		{"a submodule above the directory", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Directory, c.push.Files = "modules/net", changed("modules")
		}, triggersvc.PushMatches},
		{"a file name that no pattern can name", func(t *testing.T, c *pushCase) {
			t.Helper()
			c.setPaths(t, "modules")
			c.push.Files = changed("modules/a\nb.tf")
		}, triggersvc.PushPathsUnknown},
		{"a disabled trigger", func(_ *testing.T, c *pushCase) { c.trigger.Enabled = false }, triggersvc.PushDisabled},
		{"no settings", func(_ *testing.T, c *pushCase) { c.settings, c.fallback = nil, pushConnection }, triggersvc.PushNoLocation},
		{"no repository", func(_ *testing.T, c *pushCase) { c.settings.CodeLocation.Repository = "" }, triggersvc.PushNoLocation},
		{"no branch", func(_ *testing.T, c *pushCase) { c.settings.CodeLocation.Ref = "" }, triggersvc.PushNoLocation},
		{"no connection", func(_ *testing.T, c *pushCase) { c.settings.CodeLocation.Connection = "" }, triggersvc.PushNoLocation},
		{"the default connection", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Connection, c.fallback = "", pushConnection
		}, triggersvc.PushMatches},
		{"another connection", func(_ *testing.T, c *pushCase) { c.push.Connection = "conn-2" }, triggersvc.PushOtherConnection},
		{"another repository", func(_ *testing.T, c *pushCase) { c.push.Repository = "acme/infra2" }, triggersvc.PushOtherRepository},
		{"another branch", func(_ *testing.T, c *pushCase) { c.push.Target = "Main" }, triggersvc.PushOtherBranch},
		{"a full branch name", func(_ *testing.T, c *pushCase) { c.settings.CodeLocation.Ref = "refs/heads/main" }, triggersvc.PushMatches},
		{"a tag with the name of the branch", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Ref = "refs/tags/main"
		}, triggersvc.PushOtherBranch},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := newPushCase(t)
			tt.change(t, c)

			got, err := c.match()
			if err != nil || got != tt.want {
				t.Fatalf("MatchPush = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
}

// TestMatchPushRepository compares the forms of a repository in the unit
// settings with the path that the Git host gives.
func TestMatchPushRepository(t *testing.T) {
	t.Parallel()

	for location, want := range map[string]triggersvc.PushMatch{
		"acme/infra":                             triggersvc.PushMatches,
		"Acme/Infra":                             triggersvc.PushMatches,
		"acme/infra.git":                         triggersvc.PushMatches,
		"https://github.com/acme/infra":          triggersvc.PushMatches,
		"https://GitHub.com/acme/infra.git":      triggersvc.PushMatches,
		"https://github.com/acme/infra/":         triggersvc.PushMatches,
		"https://git.example.com/acme/infra":     triggersvc.PushOtherRepository,
		"https://github.com:8443/acme/infra":     triggersvc.PushOtherRepository,
		"https://github.com:443/acme/infra":      triggersvc.PushMatches,
		"https://github.com:/acme/infra":         triggersvc.PushMatches,
		"https://github.com/acme%2Finfra":        triggersvc.PushOtherRepository,
		"https://github.com.evil.com/acme/infra": triggersvc.PushOtherRepository,
		"https://github.com/x/acme/infra":        triggersvc.PushOtherRepository,
		"infra":                                  triggersvc.PushOtherRepository,
		"acme/\u0130nfra":                        triggersvc.PushOtherRepository,
	} {
		c := newPushCase(t)
		c.settings.CodeLocation.Repository = location

		if got, err := c.match(); err != nil || got != want {
			t.Errorf("MatchPush with the repository %q = %q, %v, want %q", location, got, err, want)
		}
	}
}

// TestMatchPushRefuses gives MatchPush input that a layer before it must not let
// through. A push from a fork is refused before every other check.
func TestMatchPushRefuses(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		change func(*testing.T, *pushCase)
		want   error
	}{
		{"a fork", func(_ *testing.T, c *pushCase) { c.push.SameRepository = false }, triggersvc.ErrFork},
		{"a fork with nothing else", func(_ *testing.T, c *pushCase) {
			var none triggersvc.Push

			c.push = none
		}, triggersvc.ErrFork},
		{"a fork and a disabled trigger", func(_ *testing.T, c *pushCase) {
			c.push.SameRepository, c.trigger.Enabled = false, false
		}, triggersvc.ErrFork},
		{"no namespace", func(_ *testing.T, c *pushCase) { c.push.Namespace = "" }, trigger.ErrInvalid},
		{"no connection", func(_ *testing.T, c *pushCase) { c.push.Connection = "" }, trigger.ErrInvalid},
		{"no host", func(_ *testing.T, c *pushCase) { c.push.Host = "" }, trigger.ErrInvalid},
		{"no repository", func(_ *testing.T, c *pushCase) { c.push.Repository = "" }, trigger.ErrInvalid},
		{"no target", func(_ *testing.T, c *pushCase) { c.push.Target = "" }, trigger.ErrInvalid},
		{"a repository with no name", func(_ *testing.T, c *pushCase) { c.push.Repository = "/" }, trigger.ErrInvalid},
		{"a repository with one part", func(_ *testing.T, c *pushCase) { c.push.Repository = "acme/.git" }, trigger.ErrInvalid},
		{"a full ref as the target", func(_ *testing.T, c *pushCase) { c.push.Target = "refs/heads/main" }, trigger.ErrInvalid},
		{"an http URL in the settings", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Repository = "http://github.com/acme/infra"
		}, unitsettings.ErrInvalid},
		{"a damaged URL in the settings", func(_ *testing.T, c *pushCase) {
			c.settings.CodeLocation.Repository = "https://github.com/%zz"
		}, unitsettings.ErrInvalid},
		{"a damaged directory", func(_ *testing.T, c *pushCase) { c.settings.CodeLocation.Directory = "../net" }, unitsettings.ErrInvalid},
		{"settings of another tool", func(t *testing.T, c *pushCase) {
			t.Helper()

			obj, err := identity.UnitObject("opentofu", "acme", "web")
			if err != nil {
				t.Fatalf("UnitObject: %v", err)
			}

			c.settings.Unit = obj.WithUnitID("a")
		}, trigger.ErrInvalid},
		{"another namespace", func(_ *testing.T, c *pushCase) { c.push.Namespace = "evil" }, trigger.ErrInvalid},
		{"another kind", func(_ *testing.T, c *pushCase) {
			c.trigger.Kind, c.trigger.Source = trigger.KindFollows, graph.Unit{Namespace: "acme", Tool: "pulumi", ID: "b"}
		}, trigger.ErrInvalid},
		{"damaged paths", func(_ *testing.T, c *pushCase) { c.trigger.Paths = trigger.StoredPaths("../x") }, trigger.ErrInvalid},
		{"a run-as principal", func(_ *testing.T, c *pushCase) { c.trigger.RunAsID = "prn-1" }, trigger.ErrRunAs},
		{"settings of another unit", func(t *testing.T, c *pushCase) {
			t.Helper()
			c.settings.Unit = pushUnit(t, "acme", "b")
		}, trigger.ErrInvalid},
		{"settings of another namespace", func(t *testing.T, c *pushCase) {
			t.Helper()
			c.settings.Unit = pushUnit(t, "evil", "a")
		}, trigger.ErrInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := newPushCase(t)
			tt.change(t, c)

			got, err := c.match()
			if !errors.Is(err, tt.want) || got != "" {
				t.Fatalf("MatchPush = %q, %v, want an error that wraps %v", got, err, tt.want)
			}
		})
	}
}

// TestMatchPushHostWithAPort matches a Git host that serves another port than 443.
func TestMatchPushHostWithAPort(t *testing.T) {
	t.Parallel()

	for location, want := range map[string]triggersvc.PushMatch{
		"https://git.example.com:8443/acme/infra": triggersvc.PushMatches,
		"https://git.example.com/acme/infra":      triggersvc.PushOtherRepository,
		"https://git.example.com:8444/acme/infra": triggersvc.PushOtherRepository,
	} {
		c := newPushCase(t)
		c.push.Host, c.settings.CodeLocation.Repository = "Git.example.com:8443", location

		if got, err := c.match(); err != nil || got != want {
			t.Errorf("MatchPush with the repository %q = %q, %v, want %q", location, got, err, want)
		}
	}
}

// TestPushMatchStarts lists the results that start a plan. A new result starts none.
func TestPushMatchStarts(t *testing.T) {
	t.Parallel()

	for m, want := range map[triggersvc.PushMatch]bool{
		triggersvc.PushMatches: true, triggersvc.PushPathsUnknown: true, triggersvc.PushDisabled: false,
		triggersvc.PushNoLocation: false, triggersvc.PushOtherConnection: false,
		triggersvc.PushOtherRepository: false, triggersvc.PushOtherBranch: false, triggersvc.PushOtherPaths: false,
		"": false, "new": false,
	} {
		if got := m.Starts(); got != want {
			t.Errorf("%q starts a plan: %v, want %v", m, got, want)
		}
	}
}
