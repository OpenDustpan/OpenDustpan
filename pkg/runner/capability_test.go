package runner_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

const (
	bitSetuid = uint64(1) << runner.CapSetuid
	bitSetgid = uint64(1) << runner.CapSetgid
	bitChown  = uint64(1)
)

// sets returns capability sets.
func sets(prm, eff, amb uint64, noNewPrivs bool) runner.CapabilitySets {
	return runner.CapabilitySets{Permitted: prm, Effective: eff, Ambient: amb, NoNewPrivs: noNewPrivs}
}

// TestCheckLauncherCapabilities is the table of the capability rule. Each row
// gives sets to the check, as if every other layer had failed.
//
// Removal test: remove the check of the ambient set, and the ambient rows pass.
func TestCheckLauncherCapabilities(t *testing.T) {
	t.Parallel()

	both := bitSetuid | bitSetgid

	tests := []struct {
		name    string
		sets    runner.CapabilitySets
		step    bool
		wantErr string
	}{
		{"no step user, all sets empty", sets(0, 0, 0, true), false, ""},
		{
			"no step user, a non-root launcher with a full bounding set",
			sets(0, 0, 0, true),
			false,
			"",
		},
		{
			"no step user, a bit in permitted",
			sets(bitChown, 0, 0, true),
			false,
			"the permitted set has the capability CAP_CHOWN, and the launcher has no step user.",
		},
		{
			"no step user, a bit in effective",
			sets(0, bitSetuid, 0, true),
			false,
			"the effective set has the capability CAP_SETUID, and the launcher has no step user.",
		},
		{
			"no step user, a bit in ambient",
			sets(0, 0, bitSetgid, true),
			false,
			"the ambient set has the capability CAP_SETGID, and the launcher has no step user.",
		},
		{"no step user, no_new_privs 0", sets(0, 0, 0, false), false, "no_new_privs is not set."},
		{"step user, exactly setuid and setgid", sets(both, both, 0, true), true, ""},
		{
			"step user, setuid missing from effective",
			sets(both, bitSetgid, 0, true),
			true,
			"capability CAP_SETUID is missing from the effective set.",
		},
		{
			"step user, setgid missing from both sets",
			sets(bitSetuid, bitSetuid, 0, true),
			true,
			"capability CAP_SETGID is missing from the effective set.",
		},
		{
			"step user, setgid missing from permitted",
			sets(bitSetuid, both, 0, true),
			true,
			"capability CAP_SETGID is missing from the permitted set.",
		},
		{
			"step user, an extra CAP_CHOWN",
			sets(both|bitChown, both, 0, true),
			true,
			"the permitted set has the capability CAP_CHOWN, which is not in the step user capabilities.",
		},
		{
			"step user, an ambient bit",
			sets(both, both, bitSetuid, true),
			true,
			"the ambient set has the capability CAP_SETUID, which is not in the step user capabilities.",
		},
		{
			"step user, no_new_privs 0",
			sets(both, both, 0, false),
			true,
			"no_new_privs is not set.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var step *runner.StepUser
			if tt.step {
				step = &runner.StepUser{UID: 3000, GID: 3000}
			}

			err := runner.CheckLauncherCapabilities(tt.sets, step)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("check = %v, want ok", err)
				}

				return
			}

			if !errors.Is(err, runner.ErrCapabilities) || !strings.HasSuffix(err.Error(), tt.wantErr) {
				t.Fatalf("check = %v, want ErrCapabilities ending with %q", err, tt.wantErr)
			}
		})
	}
}

// TestReadCapabilitySets is the table of the reader of /proc/self/status.
func TestReadCapabilitySets(t *testing.T) {
	t.Parallel()

	const good = "Name:\tx\nCapPrm:\t00000000000000c0\nCapEff:\t00000000000000c0\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\n"

	got, err := runner.ReadCapabilitySets(good)
	if err != nil || got != runner.StepUserCapabilities() {
		t.Fatalf("read = %+v, %v, want the step user capabilities", got, err)
	}

	bad := map[string]string{
		"a line twice":    good + "CapEff:\t0000000000000000\n",
		"a missing line":  strings.Replace(good, "CapAmb:\t0000000000000000\n", "", 1),
		"no CapPrm":       strings.Replace(good, "CapPrm:\t00000000000000c0\n", "", 1),
		"no CapEff":       strings.Replace(good, "CapEff:\t00000000000000c0\n", "", 1),
		"no NoNewPrivs":   strings.Replace(good, "NoNewPrivs:\t1\n", "", 1),
		"15 digits":       strings.Replace(good, "00000000000000c0\nCapEff", "0000000000000c0\nCapEff", 1),
		"17 digits":       strings.Replace(good, "CapAmb:\t0000000000000000", "CapAmb:\t00000000000000000", 1),
		"a non-hex digit": strings.Replace(good, "CapAmb:\t0000000000000000", "CapAmb:\t000000000000000g", 1),
		"NoNewPrivs 2":    strings.Replace(good, "NoNewPrivs:\t1", "NoNewPrivs:\t2", 1),
		"empty text":      "",
	}

	for name, text := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if _, err := runner.ReadCapabilitySets(text); !errors.Is(err, runner.ErrCapabilityStatus) {
				t.Fatalf("read = %v, want ErrCapabilityStatus", err)
			}
		})
	}
}

// TestReadCapabilitySetsNamesTheMissingLine checks the text of the error for
// each line that is not there: it names the line and an old gVisor. The last
// row has the lines that an old gVisor writes, as its source shows them.
//
// Removal test: remove the name of the line or of gVisor from the error, and
// each row fails.
func TestReadCapabilitySetsNamesTheMissingLine(t *testing.T) {
	t.Parallel()

	const zero = "0000000000000000"

	lines := []string{"CapPrm:\t" + zero, "CapEff:\t" + zero, "CapAmb:\t" + zero, "NoNewPrivs:\t1"}
	texts := map[string]string{}

	for i, line := range lines {
		key, _, _ := strings.Cut(line, ":")
		texts[key] = strings.Join(slices.Concat(lines[:i], lines[i+1:]), "\n")
	}

	check := func(name, status, missing string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			want := "the capability sets cannot be read: the line " + missing +
				" is missing. In a gVisor sandbox, the gVisor version may be too old"

			_, err := runner.ReadCapabilitySets(status)
			if !errors.Is(err, runner.ErrCapabilityStatus) || err.Error() != want {
				t.Fatalf("read = %v, want %q", err, want)
			}
		})
	}

	for key, status := range texts {
		check("no "+key, status, key)
	}

	check("an old gVisor", "Name:\tx\nCapInh:\t"+zero+"\nCapPrm:\t"+zero+"\nCapEff:\t"+zero+
		"\nCapBnd:\t"+zero+"\nSeccomp:\t0\n", "CapAmb")
}

// TestCapabilityString checks the names of the capabilities.
func TestCapabilityString(t *testing.T) {
	t.Parallel()

	if got := runner.CapSetuid.String(); got != "CAP_SETUID" {
		t.Fatalf("CapSetuid = %q", got)
	}

	if got := runner.Capability(200).String(); got != "CAP_200" {
		t.Fatalf("Capability(200) = %q, want CAP_200", got)
	}
}
