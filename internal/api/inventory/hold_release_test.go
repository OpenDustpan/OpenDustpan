package inventory_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	apiinventory "opendustpan.org/opendustpan/internal/api/inventory"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/audit"
)

func decodeHoldRelease(t *testing.T, body string) (changehold.ReleaseRequest, error) {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))

	return apiinventory.DecodeHoldRelease(httptest.NewRecorder(), r)
}

func TestDecodeHoldRelease(t *testing.T) {
	t.Parallel()

	const pair = `\ud83d\ude00`
	body := ` {"reason":"` + strings.Repeat(pair, audit.MaxReasonLen) + `","jobs":["job-b","job-a1-2"]} `
	got, err := decodeHoldRelease(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Jobs, []string{"job-b", "job-a1-2"}) ||
		got.Reason != strings.Repeat("😀", audit.MaxReasonLen) {
		t.Fatal("the decoder changed the jobs or the reason")
	}
}

func TestDecodeHoldReleaseRejectsBadBody(t *testing.T) {
	t.Parallel()

	const valid = `{"jobs":["job-a"],"reason":"checked"}`
	for name, body := range map[string]string{
		"empty":          "",
		"null":           "null",
		"array":          "[" + valid + "]",
		"truncated":      valid[:len(valid)-1],
		"second object":  valid + valid,
		"trailing junk":  valid + "!",
		"unknown field":  `{"jobs":["job-a"],"reason":"checked","force":true}`,
		"wrong case":     `{"Jobs":["job-a"],"reason":"checked"}`,
		"folded alias":   `{"jobs":["job-a"],"Jobs":["job-b"],"reason":"checked"}`,
		"repeated field": `{"jobs":["job-a"],"reason":"one","reason":"two"}`,
		"escaped repeat": `{"jobs":["job-a"],"\u006aobs":["job-b"],"reason":"checked"}`,
		"missing reason": `{"jobs":["job-a"]}`,
		"null reason":    `{"jobs":["job-a"],"reason":null}`,
		"blank reason":   `{"jobs":["job-a"],"reason":"  "}`,
		"number reason":  `{"jobs":["job-a"],"reason":1}`,
		"hidden reason":  `{"jobs":["job-a"],"reason":"a\u200bb"}`,
		"lone surrogate": `{"jobs":["job-a"],"reason":"\ud800"}`,
		"invalid UTF-8":  strings.ReplaceAll(valid, "checked", "\xff"),
		"long reason":    strings.ReplaceAll(valid, "checked", strings.Repeat("a", audit.MaxReasonLen+1)),
		"missing jobs":   `{"reason":"checked"}`,
		"null jobs":      `{"jobs":null,"reason":"checked"}`,
		"no jobs":        `{"jobs":[],"reason":"checked"}`,
		"scalar":         `{"jobs":"job-a","reason":"checked"}`,
		"mixed list":     `{"jobs":["job-a",null],"reason":"checked"}`,
		"number":         `{"jobs":[12],"reason":"checked"}`,
		"duplicate job":  `{"jobs":["job-a","job-\u0061"],"reason":"checked"}`,
		"missing prefix": `{"jobs":["a"],"reason":"checked"}`,
		"prefix only":    `{"jobs":["job-"],"reason":"checked"}`,
		"path":           `{"jobs":["job-a","job-private/path"],"reason":"checked"}`,
		"uppercase":      `{"jobs":["job-A"],"reason":"checked"}`,
		"long job":       strings.ReplaceAll(valid, "job-a", "job-"+strings.Repeat("a", 65)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := decodeHoldRelease(t, body)
			if !errors.Is(err, changehold.ErrInvalidRelease) || got.Jobs != nil || got.Reason != "" {
				t.Fatalf("got %+v and %v, want an empty result and an invalid request", got, err)
			}
			if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "checked") {
				t.Fatal("error includes request text")
			}
		})
	}
}

func TestDecodeHoldReleaseBoundsWholeBody(t *testing.T) {
	t.Parallel()

	const prefix = `{"jobs":["job-a"],"reason":"checked"}`
	const limit = 512 << 10
	body := prefix + strings.Repeat(" ", limit-len(prefix))
	if _, err := decodeHoldRelease(t, body); err != nil {
		t.Fatalf("at limit: %v", err)
	}
	_, err := decodeHoldRelease(t, body+" ")
	if !errors.Is(err, textbody.ErrTooLarge) || !errors.Is(err, changehold.ErrInvalidRelease) {
		t.Fatalf("over limit: %v", err)
	}
}
