package runnerapi

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestDecodeBodyHostile sends hostile bodies straight to decodeBody, as if no
// other layer checked them. Each body tries to make a second member change a
// value that the first member set, or to slip past the json tags.
func TestDecodeBodyHostile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
	}{
		{"duplicate key", `{"succeeded":true,"succeeded":false}`},
		{"escaped duplicate", `{"succeeded":true,"succ\u0065eded":false}`},
		{"case alias", `{"succeeded":true,"Succeeded":false}`},
		{"case alias alone", `{"Succeeded":true}`},
		{"duplicate unknown member", `{"succeeded":true,"graph":1,"graph":2}`},
		{"duplicate member in an ignored value", `{"succeeded":true,"graph":{"a":1,"a":2}}`},
		{"case alias of an absent member", `{"MESSAGE":"a"}`},
		{"wrong type", `{"succeeded":"true"}`},
		{"trailing data", `{"succeeded":true}{"succeeded":false}`},
		{"trailing text", `{"succeeded":true} x`},
		{"invalid UTF-8 in a value", "{\"succeeded\":true,\"message\":\"a\xffb\"}"},
		{"invalid UTF-8 in a name", "{\"succeeded\":true,\"m\xffessage\":\"a\"}"},
		{"empty body", ``},
		{"not an object", `[true]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := protocol.Finish{
				Succeeded:     false,
				Message:       "",
				ResourcesLeft: nil,
				LeaseLost:     false,
				UnstoredState: nil,
			}

			_, err := decodeBody([]byte(tc.body), &req)
			if !errors.Is(err, errBadBody) {
				t.Fatalf("decodeBody(%q) = %v, want errBadBody", tc.body, err)
			}
		})
	}
}

// TestDecodeBodyExact proves that decodeBody still reads a body that uses the
// exact json tags, with the whitespace and the newline of an encoder.
func TestDecodeBodyExact(t *testing.T) {
	t.Parallel()

	req := protocol.Finish{Succeeded: false, Message: "", ResourcesLeft: nil, LeaseLost: false, UnstoredState: nil}

	n, err := decodeBody([]byte("{\"succeeded\": true, \"message\": \"done\"}\n"), &req)
	if n != 0 || err != nil {
		t.Fatalf("decodeBody = %d, %v, want 0 and nil", n, err)
	}

	if !req.Succeeded || req.Message != "done" {
		t.Fatalf("decoded %+v, want succeeded and message done", req)
	}
}

// TestDecodeRegisterBodyStrict proves that the register body uses the strict
// decode: a second replace member cannot clear the replacement flag.
func TestDecodeRegisterBodyStrict(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		`{"base":"sv","addresses":["a.b"],"replace":true,"replace":false}`,
		`{"base":"sv","addresses":["a.b"],"replace":true,"repl\u0061ce":false}`,
		`{"base":"sv","addresses":["a.b"],"replace":true,"Replace":false}`,
		`{"base":"sv","addresses":["a.b"],"replace":true,"jobID":"j","JobID":"k"}`,
	} {
		var req claimRegisterRequest

		if _, err := decodeRegisterBody([]byte(body), &req); !errors.Is(err, errBadBody) {
			t.Errorf("decodeRegisterBody(%q) = %v, want errBadBody", body, err)
		}
	}
}

// TestDecodeBodyIgnoresNewMembers proves that decodeBody reads the members that it
// knows, and counts each other one at each depth. A case alias at a depth is refused.
func TestDecodeBodyIgnoresNewMembers(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
		want       int
		refused    bool
	}{
		{"one member", `{"exitCode":3,"new":true}`, 1, false},
		{"an object counts one time", `{"exitCode":3,"new":{"a":1,"b":[{"c":2}]}}`, 1, false},
		{"in an element", `{"exitCode":3,"helperDenials":[{"count":1,"new":1},{"new":2}],"x":null}`, 3, false},
		{"a raw value keeps its own reader", `{"exitCode":3,"runAs":{"uid":1,"new":"a"}}`, 0, false},
		{"a time and null have no members", `{"exitCode":3,"startedAt":"2026-01-02T03:04:05Z","runAs":null}`, 0, false},
		{"a case alias in an element", `{"exitCode":3,"helperDenials":[{"Count":1}]}`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var req protocol.StepEnd

			n, err := decodeBody([]byte(tc.body), &req)
			if tc.refused != errors.Is(err, errBadBody) || !tc.refused && err != nil || n != tc.want {
				t.Fatalf("decodeBody = %d, %v; want %d, refused %t", n, err, tc.want, tc.refused)
			}

			if want := 3; !tc.refused && req.ExitCode != want {
				t.Fatalf("exit code = %d, want %d", req.ExitCode, want)
			}
		})
	}
}

// TestDecodeFinishCountsNewMembers proves that the finish handler gets the number of the
// members that the server ignored, for its log line.
func TestDecodeFinishCountsNewMembers(t *testing.T) {
	t.Parallel()

	req, n, err := decodeFinish([]byte(`{"succeeded":true,"new":1,"other":2}`))
	if err != nil || n != 2 || !req.Succeeded {
		t.Fatalf("decodeFinish = %+v, %d, %v; want a success with 2 ignored members", req, n, err)
	}
}

// TestDecodeBodyBoundsNewMembers proves that a body with more unknown members than
// the bound is refused, also when they are in many elements.
func TestDecodeBodyBoundsNewMembers(t *testing.T) {
	t.Parallel()

	names := func(n int) string {
		out := make([]string, 0, n)
		for i := range n {
			out = append(out, `"new`+strconv.Itoa(i)+`":0`)
		}

		return strings.Join(out, ",")
	}

	half := strings.Repeat("a", maxIgnoredBytes/2)

	elements := strings.TrimSuffix(strings.Repeat(`{"new":0},`, maxIgnoredMembers+1), ",")

	for _, tc := range []struct {
		name, body string
		refused    bool
	}{
		{"at the bound", "{" + names(maxIgnoredMembers) + "}", false},
		{"above the bound", "{" + names(maxIgnoredMembers+1) + "}", true},
		{"values at the size bound", `{"new":"` + strings.Repeat("a", maxIgnoredBytes-3) + `"}`, false},
		{"a value above the size bound", `{"new":"` + strings.Repeat("a", maxIgnoredBytes) + `"}`, true},
		{"many names in one value", `{"new":{` + names(maxIgnoredBytes/8) + `}}`, true},
		{"values above the size bound together", `{"a":"` + half + `","b":[{"c":"` + half + `"}]}`, true},
		{"a large value of a known member", `{"logSha256":"` + strings.Repeat("a", 2*maxIgnoredBytes) + `"}`, false},
		{"above the bound in elements", `{"helperDenials":[` + elements + `]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var req protocol.StepEnd

			if _, err := decodeBody([]byte(tc.body), &req); tc.refused != errors.Is(err, errBadBody) {
				t.Fatalf("decodeBody = %v, want refused %t", err, tc.refused)
			}
		})
	}
}

// TestMemberReaderReadsATypeOneTime checks that the elements of a list share the members
// of their type. A reader that made them again for each element would let one body with
// many small elements cost seconds.
//
// The test is not parallel: AllocsPerRun panics in a parallel test. The call to
// t.Setenv marks the test as serial.
func TestMemberReaderReadsATypeOneTime(t *testing.T) {
	t.Setenv("RUNNERAPI_SERIAL_TEST", "1")

	const elements = 10_000

	body := []byte(`{"helperDenials":[` + strings.Repeat("{},", elements-1) + `{}]}`)

	allocs := testing.AllocsPerRun(1, func() {
		r := memberReader{
			dec: jsontext.NewDecoder(bytes.NewReader(body)), types: map[reflect.Type]map[string]reflect.Type{},
			ignored: 0, ignoredBytes: 0,
		}
		if err := r.value(reflect.TypeFor[protocol.StepEnd]()); err != nil {
			t.Errorf("read a list = %v", err)
		}
	})
	if allocs >= elements {
		t.Errorf("a list of %d elements made %.0f allocations, want fewer than one for each element", elements, allocs)
	}
}

// TestStepEndNeedsItsExitCode sends bodies straight to decodeStepEnd. A missing exit
// code or a wrong name of it must not read as a success.
func TestStepEndNeedsItsExitCode(t *testing.T) {
	t.Parallel()

	for _, body := range []string{
		`{}`, `{"exitCode":null}`, `{"exit_code":1}`, `{"exitcode":1}`, `{"exitCode":"1"}`, `{"runAs":{"exitCode":1}}`,
		`{"exitCode":1,"exitCode":0}`, `null`,
	} {
		var req protocol.StepEnd

		if _, err := decodeStepEnd([]byte(body), &req); err == nil {
			t.Errorf("decodeStepEnd(%s) = nil, want an error", body)
		}
	}

	for body, want := range map[string]int{
		`{"exitCode":0,"logChunks":2}`: 0, `{"exitCode":-1,"new":true,"logChunks":2}`: -1,
	} {
		var req protocol.StepEnd

		if _, err := decodeStepEnd([]byte(body), &req); err != nil || req.ExitCode != want || req.LogChunks != 2 {
			t.Errorf("decodeStepEnd(%s) = %+v, %v; want exit code %d and 2 chunks", body, req, err, want)
		}
	}
}

// TestIgnoredLogIsBounded proves that a client gets one line, and that many clients
// do not grow the memory past its bound.
func TestIgnoredLogIsBounded(t *testing.T) {
	t.Parallel()

	var l ignoredLog

	if !l.first("runner=a") || l.first("runner=a") || !l.first("runner=b") {
		t.Fatal("a client does not get exactly one line")
	}

	for i := range maxIgnoredClients * 2 {
		l.first(strconv.Itoa(i))
	}

	if len(l.seen) > maxIgnoredClients {
		t.Fatalf("the log remembers %d clients, want %d at most", len(l.seen), maxIgnoredClients)
	}
}
