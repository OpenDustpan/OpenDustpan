package github_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/forge"
)

// TestEventEnded proves that only the action "closed" says that the pull request
// ended, whatever the state in the body says.
func TestEventEnded(t *testing.T) {
	t.Parallel()

	opener := newHostOpener(t, openHost(t, forge.AuthApp).host)

	for action, want := range map[string]bool{
		"opened": false, "reopened": false, "synchronize": false, "closed": true,
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()

			body := strings.Replace(reviewBody, `"opened"`, `"`+action+`"`, 1)
			body = strings.Replace(body, `"pull_request":{`, `"pull_request":{"state":"closed","merged":true,`, 1)

			ev, err := opener.ParseEvent(t.Context(), review(body), secrets(secretCurrent))
			if err != nil || ev.Ended != want {
				t.Errorf("Ended = %t, %v; want %t", ev.Ended, err, want)
			}
		})
	}
}
