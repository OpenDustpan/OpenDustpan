package jobs_test

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
)

// withLabels returns goodBody with the member requiredLabels set to the JSON
// text raw.
func withLabels(raw string) string {
	return strings.TrimSuffix(goodBody, "}") + `,"requiredLabels":` + raw + "}"
}

// numberedLabelsJSON returns a JSON object of n labels with the keys key-0 to
// key-(n-1).
func numberedLabelsJSON(n int) string {
	pairs := make([]string, 0, n)
	for i := range n {
		pairs = append(pairs, fmt.Sprintf(`"key-%d":"v"`, i))
	}

	return "{" + strings.Join(pairs, ",") + "}"
}

// TestStartRequiredLabelsHostile sends each hostile set of required labels
// directly to the start handler. Each gets 400 and job.invalid, the answer
// does not repeat the value, and the service sees no request.
//
// Defense in depth: the job service refuses the same sets. This test does not
// rely on it, because the fake service accepts each request.
func TestStartRequiredLabelsHostile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		raw   string
		value string
	}{
		{"null", `null`, ""},
		{"an array", `["gpu"]`, ""},
		{"a string", `"gpu=a100"`, "gpu=a100"},
		{"a number value", `{"gpu":100}`, ""},
		{"a null value", `{"gpu":null}`, ""},
		{"an object value", `{"gpu":{"model":"a100"}}`, "model"},
		{"33 labels", numberedLabelsJSON(33), ""},
		{"the key GPU!", `{"GPU!":"a100"}`, "GPU!"},
		{"the key -gpu", `{"-gpu":"a100"}`, "-gpu"},
		{"a key of 64 bytes", `{"` + strings.Repeat("k", 64) + `":"a100"}`, strings.Repeat("k", 64)},
		{"a value of 64 bytes", `{"gpu":"` + strings.Repeat("v", 64) + `"}`, strings.Repeat("v", 64)},
		{"an empty value", `{"gpu":""}`, ""},
		{"a value with a control character", `{"gpu":"a100\u0007FORGED"}`, "FORGED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			starter := newFakeStarter(t)
			h := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), starter, nil)

			rec := post(t, h, testToken, withLabels(tt.raw))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"errorCode":"job.invalid"`) {
				t.Fatalf("status = %d %s, want 400 with job.invalid", rec.Code, rec.Body.String())
			}

			if tt.value != "" && strings.Contains(rec.Body.String(), tt.value) {
				t.Fatalf("body = %s, want a text that does not repeat the value", rec.Body.String())
			}

			if starter.calls() != 0 {
				t.Fatalf("the service saw %d requests, want none", starter.calls())
			}
		})
	}
}

// TestStartRequiredLabels checks that the handler copies valid required
// labels into the request, and that a start with no labels gives the service
// no labels and answers the empty object.
func TestStartRequiredLabels(t *testing.T) {
	t.Parallel()

	starter := newFakeStarter(t)
	h := newStartHandler(t, newAuthorizer(readsNamespace()...), newFakeJobs(), starter, nil)

	rec := post(t, h, testToken, withLabels(`{"gpu":"A100","zone":"eu-west.b_1"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	want := map[string]string{"gpu": "A100", "zone": "eu-west.b_1"}
	if got := starter.requests[0].RequiredLabels; !maps.Equal(got, want) {
		t.Fatalf("required labels = %v, want %v", got, want)
	}

	rec = post(t, h, testToken, goodBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s, want 201", rec.Code, rec.Body.String())
	}

	if got := starter.requests[1].RequiredLabels; len(got) != 0 {
		t.Fatalf("required labels = %v, want none", got)
	}

	if !strings.Contains(rec.Body.String(), `"requiredLabels":{}`) {
		t.Fatalf("body = %s, want requiredLabels as the empty object", rec.Body.String())
	}
}
