package chat_test

import (
	"bytes"
	"maps"
	"net/http"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/chat"
	"opendustpan.org/opendustpan/pkg/notify/chat/matrix"
	"opendustpan.org/opendustpan/pkg/notify/chat/mattermost"
	"opendustpan.org/opendustpan/pkg/notify/chat/slack"
	"opendustpan.org/opendustpan/pkg/notify/chat/teams"
)

func TestOutageAttributes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		renderer chat.Renderer
		host     string
		path     string
		answer   string
	}{
		{slack.New(), "hooks.slack.com", hookPath, "ok"},
		{mattermost.New(), "chat.example.com", "/hooks/test", "ok"},
		{teams.New(), "test.api.powerplatform.com", "/hooks/test", "1"},
		{
			matrix.New(), "chat.example.com",
			"/_matrix/client/v3/rooms/%21room%3Aexample.org", `{"event_id":"$e1:example.org"}`,
		},
	} {
		t.Run(string(tc.renderer.Platform()), func(t *testing.T) {
			t.Parallel()

			recv := newReceiver(t)
			recv.set(reply(http.StatusOK, tc.answer))
			sender := newAuthSender(t, recv, tc.renderer)
			m := message()
			m.Sink.Platform = string(tc.renderer.Platform())
			m.Sink.Target = tc.host
			m.To = "https://" + tc.host + tc.path
			if tc.renderer.Platform() == chat.Matrix {
				m.Secrets = [][]byte{[]byte(authCanary)}
			}

			checkOutageRequests(t, sender, recv, m)
		})
	}
}

func checkOutageRequests(t *testing.T, sender *chat.Sender, recv *receiver, m notify.Message) {
	t.Helper()

	m.Notification.Type = "trigger.delivery-delayed"
	m.Notification.Attributes = map[string]string{"wait": "PublicCanary"}
	if err := sender.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}

	m.Notification.Attributes["sourceUnitId"] = "SourceCanary"
	before := maps.Clone(m.Notification.Attributes)
	if err := sender.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(before, m.Notification.Attributes) {
		t.Fatal("sender changed the attributes of the reader")
	}

	m.Notification.Type = notify.JobFailed
	if err := sender.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}

	got := recv.requests()
	if len(got) != 3 {
		t.Fatalf("got %d requests, want 3", len(got))
	}
	if !reflect.DeepEqual(got[0], got[1]) || !bytes.Contains(got[1].body, []byte("PublicCanary")) {
		t.Error("the private attribute changed the outage request or the public field is missing")
	}
	for _, s := range []string{"sourceUnitId", "SourceCanary", "PublicCanary"} {
		if !bytes.Contains(got[2].body, []byte(s)) {
			t.Error("a job notification lost an attribute")
		}
	}
}
