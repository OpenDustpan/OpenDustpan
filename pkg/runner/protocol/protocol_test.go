package protocol_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

func TestDurationIsMilliseconds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   time.Duration
		want string
	}{
		{90 * time.Second, "90000"},
		{1500 * time.Microsecond, "1"},
		{0, "0"},
	}

	for _, tc := range cases {
		b, err := json.Marshal(protocol.FromStd(tc.in))
		if err != nil || string(b) != tc.want {
			t.Errorf("Marshal(%v) = %s, %v, want %s", tc.in, b, err, tc.want)
		}
	}

	if got := protocol.FromStd(90 * time.Second).Std(); got != 90*time.Second {
		t.Errorf("Std = %v, want 90s", got)
	}
}

// TestSupportedRange proves that a client gets the range of version-unsupported
// in its exact form only, and "" for any other value or code.
func TestSupportedRange(t *testing.T) {
	t.Parallel()

	const (
		valid = "1.6.x to 1.8.x"
		old   = protocol.ErrorVersionUnsupported
	)

	// The longest range has 32 bytes.
	longest := "1.6.x to 1." + strings.Repeat("8", 19) + ".x"

	for _, tc := range []struct{ name, code, supported, want string }{
		{"valid range", old, valid, valid},
		{"longest range", old, longest, longest},
		{"one byte too long", old, "1.6.x to 1." + strings.Repeat("8", 20) + ".x", ""},
		{"no range", old, "", ""},
		{"text before the range", old, "x" + valid, ""},
		{"text after the range", old, valid + "x", ""},
		{"a line feed at the end", old, valid + "\n", ""},
		{"an escape sequence", old, "\x1b[2J" + valid, ""},
		{"a NUL byte", old, "1.6.x\x00to 1.8.x", ""},
		{"any byte for the dot", old, "1-6-x to 1-8-x", ""},
		{"a leading zero", old, "1.06.x to 1.8.x", ""},
		{"an escape byte for the first dot before x", old, "1.6\x1bx to 1.8.x", ""},
		{"a leading zero in the first number", old, "01.6.x to 1.8.x", ""},
		{"a first digit that is not ASCII", old, "\u0666.6.x to 1.8.x", ""},
		{"an upper-case X", old, "1.6.X to 1.8.x", ""},
		{"one release", old, "1.0.x to 1.0.x", "1.0.x to 1.0.x"},
		{"more digits in the last release", old, "1.9.x to 1.10.x", "1.9.x to 1.10.x"},
		{"an older major release first", old, "1.6.x to 2.8.x", ""},
		{"a newer major release first", old, "2.6.x to 1.8.x", ""},
		{"the first release after the last", old, "1.8.x to 1.6.x", ""},
		{"the first release after the last, with more digits", old, "1.10.x to 1.9.x", ""},
		{"another code", protocol.ErrorVersionAhead, valid, ""},
		{"no code", "", valid, ""},
	} {
		e := &protocol.Error{Code: tc.code, Message: "", Supported: tc.supported}
		if got := e.SupportedRange(); got != tc.want {
			t.Errorf("%s: SupportedRange() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPathsAreUnderThePrefix(t *testing.T) {
	t.Parallel()

	for _, p := range []string{
		protocol.PathJoin, protocol.PathRotate, protocol.PathHeartbeat, protocol.PathPoll, protocol.PathClaimHandoff,
		protocol.PathClaimRenew, protocol.PathClaimRelease, protocol.PathSession, protocol.PathSessionRenew,
		protocol.PathSessionFilesManifest, protocol.PathSessionFilesTar, protocol.PathSessionVariables,
		protocol.PathSessionSource, protocol.PathSessionSourceObject, protocol.PathSessionPlanPart,
		protocol.PathSessionCredentials, protocol.PathSessionStepBegin, protocol.PathSessionStepEnd,
		protocol.PathSessionLog, protocol.PathSessionPlanUpload, protocol.PathSessionPlanCommit,
		protocol.PathSessionSweepReport, protocol.PathSessionFinish,
	} {
		if len(p) <= len(protocol.Prefix) || p[:len(protocol.Prefix)+1] != protocol.Prefix+"/" {
			t.Errorf("path %s is not under %s", p, protocol.Prefix)
		}
	}
}

func TestErrorShape(t *testing.T) {
	t.Parallel()

	b, err := json.Marshal(protocol.Error{Code: protocol.ErrorClaimLost, Message: "claim is lost", Supported: ""})
	if err != nil || string(b) != `{"code":"claim-lost","message":"claim is lost"}` {
		t.Fatalf("Marshal = %s, %v", b, err)
	}
}

func TestNeedsNonce(t *testing.T) {
	t.Parallel()

	for _, p := range []string{protocol.PathRotate, protocol.PathPoll, protocol.PathClaimHandoff, protocol.PathSession} {
		if !protocol.NeedsNonce(p) {
			t.Errorf("NeedsNonce(%s) = false, want true", p)
		}
	}

	for _, p := range []string{
		protocol.PathHeartbeat, protocol.PathClaimRenew, protocol.PathSessionRenew, protocol.PathSessionLog,
		protocol.PathSessionStepBegin, protocol.PathSessionPlanCommit, protocol.PathSessionFinish,
	} {
		if protocol.NeedsNonce(p) {
			t.Errorf("NeedsNonce(%s) = true, want false: the request is safe to repeat", p)
		}
	}
}

func TestSweepReportIsASessionPath(t *testing.T) {
	t.Parallel()

	if protocol.PathSessionSweepReport != "/runner/v1/session/sweep-report" {
		t.Fatalf("PathSessionSweepReport = %s", protocol.PathSessionSweepReport)
	}
}

// TestAssignmentProfile checks the wire shape of the profile of an
// assignment: a named profile survives a round trip, and an empty profile is
// left out of the JSON.
func TestAssignmentProfile(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		profile string
		member  bool
	}{
		{name: "a named profile", profile: "prod", member: true},
		{name: "no profile", profile: "", member: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			member, got := roundTripProfile(t, tc.profile)
			if member != tc.member {
				t.Fatalf("JSON has the member profile = %t, want %t", member, tc.member)
			}

			if got != tc.profile {
				t.Fatalf("round trip profile = %q, want %q", got, tc.profile)
			}
		})
	}
}

// roundTripProfile encodes an assignment with the profile, and returns
// whether the JSON has the member profile and the profile that the decode
// gives back.
func roundTripProfile(t *testing.T, profile string) (bool, string) {
	t.Helper()

	in := protocol.Assignment{
		Namespace: "acme",
		Unit:      "",
		Tool:      "",
		Job:       "",
		Phase:     "",
		Sweep:     "",
		ServerURL: "",
		Source:    nil,
		FileSet:   nil,
		Variables: false,
		TimeLimit: 0, Steps: nil,
		Plan:           nil,
		GitCredentials: "",
		GitHelper:      "",
		Profile:        profile,
		Profiles:       nil,
	}

	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var members map[string]json.RawMessage
	if err := json.Unmarshal(b, &members); err != nil {
		t.Fatalf("Unmarshal into a map: %v", err)
	}

	var out protocol.Assignment
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	_, member := members["profile"]

	return member, out.Profile
}

// TestAssignmentInputs checks the wire shape of the uploaded files and of the
// run variables: a launcher of another release reads these names.
func TestAssignmentInputs(t *testing.T) {
	t.Parallel()

	var a protocol.Assignment

	plain, err := json.Marshal(a)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	for _, member := range []string{"fileSet", "variables"} {
		if strings.Contains(string(plain), member) {
			t.Errorf("an assignment without inputs has the member %s: %s", member, plain)
		}
	}

	a.Variables = true
	a.FileSet = &protocol.FileSet{
		Digest: "sha256:aa", ManifestSize: 1, TarSize: 2,
		Limits: protocol.FileSetLimits{Manifest: 3, Tar: 7, Content: 4, File: 5, Entries: 6},
	}

	full, err := json.Marshal(a)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	const want = `"fileSet":{"digest":"sha256:aa","manifestSize":1,"tarSize":2,` +
		`"limits":{"manifest":3,"tar":7,"content":4,"file":5,"entries":6}},"variables":true`
	if !strings.Contains(string(full), want) {
		t.Errorf("assignment = %s, want it to hold %s", full, want)
	}

	vars, err := json.Marshal(protocol.RunVariables{
		Variables: []protocol.RunVariable{{Name: "region", Value: `"eu"`}},
	})
	if err != nil || string(vars) != `{"variables":[{"name":"region","value":"\"eu\""}]}` {
		t.Errorf("run variables = %s, %v", vars, err)
	}
}

// TestOutputNeeded checks the wire shape of the needed flag of a declared
// output: true is present, and false is left out of the JSON.
func TestOutputNeeded(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		needed bool
		member bool
	}{
		{name: "an output that a later phase needs", needed: true, member: true},
		{name: "an output that no later phase needs", needed: false, member: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			member, got := roundTripOutput(t, tc.needed)
			if member != tc.member {
				t.Fatalf("JSON has the member needed = %t, want %t", member, tc.member)
			}

			if got.Needed != tc.needed {
				t.Fatalf("round trip needed = %t, want %t", got.Needed, tc.needed)
			}
		})
	}
}

// roundTripOutput encodes an output with the needed flag, and returns
// whether the JSON has the member needed and the output that the decode
// gives back.
func roundTripOutput(t *testing.T, needed bool) (bool, protocol.Output) {
	t.Helper()

	in := protocol.Output{Kind: "plan-apply", Path: "tfplan", Args: nil, StandardOutput: false, Needed: needed}

	b, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var members map[string]json.RawMessage
	if err := json.Unmarshal(b, &members); err != nil {
		t.Fatalf("Unmarshal into a map: %v", err)
	}

	var out protocol.Output
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	_, member := members["needed"]

	return member, out
}

func TestStandardOutputSources(t *testing.T) {
	t.Parallel()
	for _, fields := range []string{
		`"standardOutput":true,"needed":"no"`,
		`"standardOutput":false`, `"standardOutput":null`, `"standardOutput":true,"path":""`,
		`"standardOutput":true,"args":[]`, `"standardOutput":true,"args":null`,
		`"standardOutput":true,"standardOutput":true`, `"ſtandardOutput":true`,
		`"standardOutput":true,"argſ":["true"]`, `"path":"plan","args":["true"]`,
		`"args":[]`, `"args":0`, `"path":""`, `"needed":true`,
	} {
		var o protocol.Output
		err := json.Unmarshal([]byte(`{"kind":"plan-display",`+fields+`}`), &o)
		if !errors.Is(err, protocol.ErrDisplay) {
			t.Errorf("accepted %s", fields)
		}
	}
}
