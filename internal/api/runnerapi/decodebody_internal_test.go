package runnerapi

import (
	"errors"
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
		{"unknown member", `{"succeeded":true,"graph":{}}`},
		{"trailing data", `{"succeeded":true}{"succeeded":false}`},
		{"trailing text", `{"succeeded":true} x`},
		{"invalid UTF-8 in a value", "{\"succeeded\":true,\"message\":\"a\xffb\"}"},
		{"invalid UTF-8 in a name", "{\"succeeded\":true,\"m\xffessage\":\"a\"}"},
		{"empty body", ``},
		{"not an object", `[true]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := protocol.Finish{Succeeded: false, Message: "", ResourcesLeft: nil}

			err := decodeBody([]byte(tc.body), &req)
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

	req := protocol.Finish{Succeeded: false, Message: "", ResourcesLeft: nil}

	if err := decodeBody([]byte("{\"succeeded\": true, \"message\": \"done\"}\n"), &req); err != nil {
		t.Fatalf("decodeBody = %v, want nil", err)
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

		if err := decodeRegisterBody([]byte(body), &req); !errors.Is(err, errBadBody) {
			t.Errorf("decodeRegisterBody(%q) = %v, want errBadBody", body, err)
		}
	}
}
