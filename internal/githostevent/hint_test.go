package githostevent_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/pkg/forge"
)

const (
	opKind = "git-host-event.review"
	apiURL = "https://api.github.com"
)

// TestPlanHintNamesTheObject proves that the operation gets the IDs of the event
// and the Git host of the registration, and no text of the event.
func TestPlanHintNamesTheObject(t *testing.T) {
	t.Parallel()

	var ev forge.Event

	ev.InstallationID, ev.RepoID, ev.Repo, ev.ReviewID, ev.DeliveryID = "101", "44", "acme/app", "7", "d-1"
	ev.Sender.Login = "octocat"

	req, needed, err := githostevent.PlanHint(opKind, 2)(ev, forge.KindGitHub, apiURL)
	if err != nil || !needed || req.Kind != opKind || req.Version != 2 || string(req.Input) != goodHint {
		t.Fatalf("plan = %+v, %t, %v, want an operation with the input %s", req, needed, err, goodHint)
	}

	want := githostevent.Hint{
		Forge: forge.KindGitHub, APIAddress: apiURL, InstallationID: "101", RepoID: "44", Repo: "acme/app",
		ReviewID: "7", DeliveryID: "d-1",
	}
	if got, parseErr := githostevent.ParseHint(req.Input); parseErr != nil || got != want {
		t.Fatalf("hint = %+v, %v, want %+v", got, parseErr, want)
	}
}

// TestPlanHintRefusesAnEventWithNoObject proves that no operation starts that
// could never read its input.
func TestPlanHintRefusesAnEventWithNoObject(t *testing.T) {
	t.Parallel()

	var ev forge.Event

	ev.InstallationID, ev.DeliveryID = "101", "d-1"

	_, needed, err := githostevent.PlanHint(opKind, 0)(ev, forge.KindGitHub, apiURL)
	if needed || !errors.Is(err, forge.ErrInvalid) {
		t.Fatalf("plan = %t, %v, want ErrInvalid", needed, err)
	}
}

// goodHint is the encoding of one hint.
const goodHint = `{"forge":"github","apiAddress":"https://api.github.com","installationID":"101","repoID":"44","repo":"acme/app",` +
	`"reviewID":"7","deliveryID":"d-1"}`

func TestParseHintRefusesHostileInput(t *testing.T) {
	t.Parallel()

	if _, err := githostevent.ParseHint([]byte(goodHint)); err != nil {
		t.Fatalf("parse a good hint: %v", err)
	}

	swap := func(old, replacement string) string { return strings.Replace(goodHint, old, replacement, 1) }

	for name, input := range map[string]string{
		"empty":                     "",
		"null":                      "null",
		"a list":                    "[]",
		"an unknown field":          swap(`"d-1"}`, `"d-1","extra":1}`),
		"two values":                goodHint + goodHint,
		"a field twice":             swap(`"repoID"`, `"installationID":"102","repoID"`),
		"a field in other letters":  swap(`"forge"`, `"FORGE"`),
		"no forge":                  swap(`"forge":"github",`, ""),
		"an unknown forge":          swap(`"github"`, `"nope"`),
		"a wrong type":              swap(`"github"`, "1"),
		"no address":                swap(`"apiAddress":"https://api.github.com",`, ""),
		"a plain address":           swap("https:", "http:"),
		"an address with a user":    swap("https://", "https://a@"),
		"no installation":           swap(`"installationID":"101",`, ""),
		"a hostile installation":    swap(`"101"`, `"1/../2"`),
		"no repository ID":          swap(`"repoID":"44",`, ""),
		"a hostile repository ID":   swap(`"44"`, `"44?x"`),
		"no repository":             swap(`"repo":"acme/app",`, ""),
		"a repository with a query": swap("acme/app", "acme/app?x"),
		"a repository with dots":    swap("acme/app", "../app"),
		"a repository that is long": swap("acme/app", "acme/"+strings.Repeat("a", 300)),
		"no review":                 swap(`"reviewID":"7",`, ""),
		"a hostile review":          swap(`"7"`, `"7/../8"`),
		"no delivery":               swap(`,"deliveryID":"d-1"`, ""),
		"a delivery with a newline": swap("d-1", `d\n1`),
		"a delivery that is long":   swap("d-1", strings.Repeat("d", 300)),
		"an input that is large":    goodHint + strings.Repeat(" ", forge.MaxEventInputBytes),
	} {
		if _, err := githostevent.ParseHint([]byte(input)); !errors.Is(err, forge.ErrInvalid) {
			t.Errorf("parse %s = %v, want ErrInvalid", name, err)
		}
	}
}
