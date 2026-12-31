package tfe

import (
	"slices"
	"strings"
	"testing"
)

func TestParseForceUnlockJobs(t *testing.T) {
	t.Parallel()
	body := `{"data":{"attributes":{"reason":"checked","jobs":["job-b","job-a"]}}}`
	got, err := parseForceUnlock([]byte(body))
	if err != nil || !slices.Equal(got.Jobs, []string{"job-b", "job-a"}) || got.Reason != "checked" ||
		got.LockID != "" || got.LockHolder != "" {
		t.Fatalf("lost release preconditions: %+v, %v", got, err)
	}
	for name, invalid := range map[string]string{
		"missing reason":    `"jobs":["job-a"]`,
		"blank reason":      `"reason":"  ","jobs":["job-a"]`,
		"null":              `"reason":"ok","jobs":null`,
		"empty":             `"reason":"ok","jobs":[]`,
		"wrong type":        `"reason":"ok","jobs":"job-a"`,
		"mixed":             `"reason":"ok","jobs":["job-a",null]`,
		"duplicate ID":      `"reason":"ok","jobs":["job-a","job-\u0061"]`,
		"invalid ID":        `"reason":"ok","jobs":["job-a","job-B"]`,
		"long ID":           `"reason":"ok","jobs":["job-` + strings.Repeat("x", 1024) + `"]`,
		"wrong case":        `"reason":"ok","Jobs":["job-a"]`,
		"duplicate list":    `"reason":"ok","jobs":["job-a"],"j\u006fbs":["job-b"]`,
		"duplicate reason":  `"reason":"x","reason":"ok","jobs":["job-a"]`,
		"unknown":           `"reason":"ok","jobs":["job-a"],"other":true`,
		"lock selectors":    `"reason":"ok","jobs":["job-a"],"lock-id":"id","lock-holder":"al"`,
		"empty lock":        `"reason":"ok","jobs":["job-a"],"lock-id":""`,
		"empty holder":      `"reason":"ok","jobs":["job-a"],"lock-holder":""`,
		"null lock":         `"reason":"ok","jobs":["job-a"],"lock-id":null`,
		"holder without ID": `"reason":"ok","jobs":["job-a"],"lock-holder":"al"`,
		"surrogate":         `"reason":"\ud800","jobs":["job-a"]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := parseForceUnlock([]byte(`{"data":{"attributes":{` + invalid + `}}}`))
			if err == nil || got.Jobs != nil || got.Reason != "" {
				t.Fatalf("accepted malformed job preconditions: %+v, %v", got, err)
			}
		})
	}
}
