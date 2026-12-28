package runner

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Capability is the number of a Linux capability.
type Capability uint8

// The capabilities that the launcher uses.
const (
	// CapSetgid is CAP_SETGID.
	CapSetgid Capability = 6
	// CapSetuid is CAP_SETUID.
	CapSetuid Capability = 7
)

// capabilityNames returns the names of the capabilities of the Linux kernel, by
// number. A number above the table has the name CAP_<number>.
func capabilityNames() []string {
	return []string{
		"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL",
		"CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP", "CAP_LINUX_IMMUTABLE", "CAP_NET_BIND_SERVICE",
		"CAP_NET_BROADCAST", "CAP_NET_ADMIN", "CAP_NET_RAW", "CAP_IPC_LOCK", "CAP_IPC_OWNER", "CAP_SYS_MODULE",
		"CAP_SYS_RAWIO", "CAP_SYS_CHROOT", "CAP_SYS_PTRACE", "CAP_SYS_PACCT", "CAP_SYS_ADMIN", "CAP_SYS_BOOT",
		"CAP_SYS_NICE", "CAP_SYS_RESOURCE", "CAP_SYS_TIME", "CAP_SYS_TTY_CONFIG", "CAP_MKNOD", "CAP_LEASE",
		"CAP_AUDIT_WRITE", "CAP_AUDIT_CONTROL", "CAP_SETFCAP", "CAP_MAC_OVERRIDE", "CAP_MAC_ADMIN", "CAP_SYSLOG",
		"CAP_WAKE_ALARM", "CAP_BLOCK_SUSPEND", "CAP_AUDIT_READ", "CAP_PERFMON", "CAP_BPF", "CAP_CHECKPOINT_RESTORE",
	}
}

// String returns the name of c, for example CAP_SETUID.
func (c Capability) String() string {
	if names := capabilityNames(); int(c) < len(names) {
		return names[c]
	}

	return "CAP_" + strconv.Itoa(int(c))
}

// CapabilitySets holds the capability sets of a process and its no_new_privs
// flag, as /proc/self/status shows them.
type CapabilitySets struct {
	// Permitted, Effective and Ambient have bit n set for the capability n.
	Permitted uint64
	Effective uint64
	Ambient   uint64
	// NoNewPrivs is the no_new_privs flag.
	NoNewPrivs bool
}

// Errors of the capability rule.
var (
	// ErrCapabilityStatus reports a status text that cannot be read as capability
	// sets.
	ErrCapabilityStatus = errors.New("the capability sets cannot be read")
	// ErrCapabilities reports capability sets that the rule of the launcher
	// refuses.
	ErrCapabilities = errors.New("the capability sets of the launcher are not valid")
)

// StepUserCapabilities returns the sets of a launcher with a step user: the
// permitted and the effective set hold CAP_SETUID and CAP_SETGID and nothing
// else, the ambient set is empty and no_new_privs is set.
func StepUserCapabilities() CapabilitySets {
	both := uint64(1)<<CapSetuid | uint64(1)<<CapSetgid

	return CapabilitySets{Permitted: both, Effective: both, Ambient: 0, NoNewPrivs: true}
}

// The keys of /proc/self/status that the reader takes.
const (
	keyPermitted  = "CapPrm"
	keyEffective  = "CapEff"
	keyAmbient    = "CapAmb"
	keyNoNewPrivs = "NoNewPrivs"
)

// capHexDigits is the number of hexadecimal digits of a capability value in
// /proc/self/status.
const capHexDigits = 16

// ReadCapabilitySets reads the lines CapPrm, CapEff, CapAmb and NoNewPrivs of
// the text of /proc/self/status. Each line must be there once. A capability
// value has 16 hexadecimal digits, and NoNewPrivs is 0 or 1. The error for a
// line that is not there names the line and gives an old gVisor as a possible
// reason: in the gVisor source, old versions write no CapAmb and no NoNewPrivs.
func ReadCapabilitySets(status string) (CapabilitySets, error) {
	var (
		sets CapabilitySets
		seen = map[string]bool{}
	)

	for line := range strings.SplitSeq(status, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}

		switch key {
		case keyPermitted, keyEffective, keyAmbient, keyNoNewPrivs:
		default:
			continue
		}

		if seen[key] {
			return CapabilitySets{}, fmt.Errorf("%w: the line %s is there twice", ErrCapabilityStatus, key)
		}

		seen[key] = true

		if err := setCapabilityField(&sets, key, strings.TrimSpace(value)); err != nil {
			return CapabilitySets{}, err
		}
	}

	for _, key := range []string{keyPermitted, keyEffective, keyAmbient, keyNoNewPrivs} {
		if !seen[key] {
			return CapabilitySets{}, fmt.Errorf(
				"%w: the line %s is missing. In a gVisor sandbox, the gVisor version may be too old",
				ErrCapabilityStatus, key,
			)
		}
	}

	return sets, nil
}

// setCapabilityField sets the field of sets that the status key names.
func setCapabilityField(sets *CapabilitySets, key, value string) error {
	if key == keyNoNewPrivs {
		switch value {
		case "0":
			sets.NoNewPrivs = false
		case "1":
			sets.NoNewPrivs = true
		default:
			return fmt.Errorf("%w: NoNewPrivs is %q, not 0 or 1", ErrCapabilityStatus, value)
		}

		return nil
	}

	n, err := parseCapabilityHex(key, value)
	if err != nil {
		return err
	}

	switch key {
	case keyPermitted:
		sets.Permitted = n
	case keyEffective:
		sets.Effective = n
	default:
		sets.Ambient = n
	}

	return nil
}

// parseCapabilityHex parses a capability value of 16 hexadecimal digits.
func parseCapabilityHex(key, value string) (uint64, error) {
	if len(value) != capHexDigits {
		return 0, fmt.Errorf("%w: %s has %d digits, not %d", ErrCapabilityStatus, key, len(value), capHexDigits)
	}

	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return 0, fmt.Errorf("%w: %s is not hexadecimal", ErrCapabilityStatus, key)
		}
	}

	n, err := strconv.ParseUint(value, 16, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %w", ErrCapabilityStatus, key, err)
	}

	return n, nil
}

// CheckLauncherCapabilities checks the sets of the launcher in the mode run.
// A nil step means that the launcher has no step user. With no step user, the permitted, the effective and the ambient
// set must be
// empty. With a step user, the permitted and the effective set must hold
// CAP_SETUID and CAP_SETGID and nothing else, and the ambient set must be
// empty. In both cases no_new_privs must be set. The bounding set is not
// checked: with an empty permitted set and no_new_privs, execve gives no
// capability, so a full bounding set gives nothing to a step.
func CheckLauncherCapabilities(sets CapabilitySets, step *StepUser) error {
	hasStepUser := step != nil
	want := CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}
	if hasStepUser {
		want = StepUserCapabilities()
	}

	if hasStepUser {
		for _, c := range []Capability{CapSetuid, CapSetgid} {
			if sets.Effective&(1<<c) == 0 {
				return capabilityRefusal(fmt.Sprintf("capability %s is missing from the effective set.", c))
			}

			if sets.Permitted&(1<<c) == 0 {
				return capabilityRefusal(fmt.Sprintf("capability %s is missing from the permitted set.", c))
			}
		}
	}

	for _, set := range []struct {
		name string
		got  uint64
		want uint64
	}{
		{"permitted", sets.Permitted, want.Permitted},
		{"effective", sets.Effective, want.Effective},
		{"ambient", sets.Ambient, want.Ambient},
	} {
		if extra := set.got &^ set.want; extra != 0 {
			return extraCapability(set.name, extra, step)
		}
	}

	if !sets.NoNewPrivs {
		return capabilityRefusal("no_new_privs is not set.")
	}

	return nil
}

// extraCapability returns the error for the lowest capability of extra, which
// the named set holds and the rule does not allow.
func extraCapability(set string, extra uint64, step *StepUser) error {
	var bit Capability

	for extra&1 == 0 {
		extra >>= 1
		bit++
	}

	if step != nil {
		return capabilityRefusal(fmt.Sprintf(
			"the %s set has the capability %s, which is not in the step user capabilities.", set, bit,
		))
	}

	return capabilityRefusal(fmt.Sprintf(
		"the %s set has the capability %s, and the launcher has no step user.", set, bit,
	))
}

// CapabilityError is the refusal of the capability rule. Its text is the line
// that the launcher logs, with its full stop.
type CapabilityError struct {
	// Reason is the text of the refusal.
	Reason string
}

// Error returns the reason.
func (e *CapabilityError) Error() string { return e.Reason }

// Is reports that a CapabilityError is ErrCapabilities.
func (e *CapabilityError) Is(target error) bool { return target == ErrCapabilities }

// capabilityRefusal returns a CapabilityError with the reason.
func capabilityRefusal(reason string) error {
	return &CapabilityError{Reason: reason}
}
