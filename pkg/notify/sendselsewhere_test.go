package notify_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
)

// TestSendsElsewhere is the table of the changes of a sink that count as
// another place, so that the store suspends its subscriptions, and of the
// changes of a signing key, which do not.
func TestSendsElsewhere(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		kind        notify.SinkKind
		target      string
		before, now []string
		want        bool
	}{
		{"nothing", notify.SinkWebhook, "a.example", []string{"url", "k1"}, []string{"url", "k1"}, false},
		{"a second key", notify.SinkWebhook, "a.example", []string{"url", "k1"}, []string{"url", "k1", "k2"}, false},
		{"one key less", notify.SinkWebhook, "a.example", []string{"url", "k1", "k2"}, []string{"url", "k2"}, false},
		{"a new URL", notify.SinkWebhook, "a.example", []string{"url", "k1"}, []string{"url2", "k1"}, true},
		{"a new URL and a new key", notify.SinkWebhook, "a.example", []string{"url", "k1"}, []string{"url2", "k2"}, true},
		{"a key in the place of the URL", notify.SinkWebhook, "a.example", []string{"url", "k1"}, []string{"k1", "url"}, true},
		{"a new host", notify.SinkWebhook, "b.example", []string{"url", "k1"}, []string{"url", "k1"}, true},
		{"no stored item", notify.SinkWebhook, "a.example", nil, []string{"url", "k1"}, true},
		{"no item", notify.SinkWebhook, "a.example", []string{"url", "k1"}, nil, true},
		{"no item at all", notify.SinkWebhook, "a.example", nil, nil, true},
		{"the same chat items", notify.SinkChat, "a.example", []string{"url", "tok"}, []string{"url", "tok"}, false},
		{"a new chat token", notify.SinkChat, "a.example", []string{"url", "tok"}, []string{"url", "tok2"}, true},
		{"no chat token", notify.SinkChat, "a.example", []string{"url", "tok"}, []string{"url"}, true},
		{"a first chat token", notify.SinkChat, "a.example", []string{"url"}, []string{"url", "tok"}, true},
		{"a new item of an unknown kind", "pager", "a.example", []string{"url", "k1"}, []string{"url", "k2"}, true},
		{"a new email address", notify.SinkEmail, "b@example.com", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var s notify.Sink

			s.Kind, s.Target, s.SecretRefs = tc.kind, tc.target, tc.now

			if got := s.SendsElsewhere("a.example", tc.before); got != tc.want {
				t.Fatalf("SendsElsewhere = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSinkRefusesARepeatedRef proves that a webhook sink cannot name its URL
// item a second time in the place of its signing key.
func TestSinkRefusesARepeatedRef(t *testing.T) {
	t.Parallel()

	s := notify.Sink{
		ID: "snk-1", Scope: notify.NewNamespaceScope("ns-shop", "shop"), Kind: notify.SinkWebhook, Name: "Ops",
		Platform: "", Target: "hooks.example.com", SecretRefs: []string{"itm-url", "itm-key"}, CreatedBy: "alice",
		Version: 1,
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate = %v, want nil", err)
	}

	for _, refs := range [][]string{{"itm-url", "itm-url"}, {"itm-url", "itm-key", "itm-url"}} {
		s.SecretRefs = refs

		if err := s.Validate(); !errors.Is(err, notify.ErrInvalid) {
			t.Errorf("Validate with the refs %v = %v, want ErrInvalid", refs, err)
		}
	}
}
