package webhook_test

import (
	"bytes"
	"maps"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/notify/webhook"
)

func TestOutageAttributes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		attrs map[string]string
		want  string
	}{
		{"nil", nil, "{}"},
		{"empty value", map[string]string{"sourceUnitId": ""}, "{}"},
		{"only source", map[string]string{"sourceUnitId": "SourceCanary"}, "{}"},
		{"malformed ID", map[string]string{"sourceUnitId": "SourceCanary\xff"}, "{}"},
		{"mixed", map[string]string{"z": "Last", "sourceUnitId": "SourceCanary", "a": "First"}, `{"a":"First","z":"Last"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			n := notification()
			n.Type = "trigger.delivery-delayed"
			n.Attributes = tc.attrs
			before := maps.Clone(tc.attrs)
			body := encoded(t, n)
			if !bytes.Contains(body, []byte(`"attributes":`+tc.want)) {
				t.Error("wrong attributes or key order")
			}
			for _, s := range []string{"sourceUnitId", "SourceCanary"} {
				if bytes.Contains(body, []byte(s)) {
					t.Error("the body holds a private attribute")
				}
			}
			if !bytes.Equal(body, encoded(t, n)) || !reflect.DeepEqual(n.Attributes, before) {
				t.Error("encoding changed the body or input")
			}
		})
	}
}

func encoded(t *testing.T, n notify.Notification) []byte {
	t.Helper()

	body, err := webhook.Encode(n)
	if err != nil {
		t.Fatal(err)
	}

	return body
}

func TestOutageSignedRequest(t *testing.T) {
	t.Parallel()

	recv := newReceiver(t)
	sender := recv.sender(t)
	m := message([]byte(canary))
	m.Notification.Type = "trigger.delivery-delayed"
	if err := sender.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}

	m.Notification.Attributes["sourceUnitId"] = "SourceCanary"
	before := maps.Clone(m.Notification.Attributes)
	if err := sender.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}

	got := recv.requests()
	if len(got) != 2 {
		t.Fatalf("got %d requests, want 2", len(got))
	}
	if !bytes.Equal(got[0].body, got[1].body) || !reflect.DeepEqual(got[0].header, got[1].header) ||
		got[0].path != got[1].path || got[0].method != got[1].method {
		t.Error("the private attribute changed the signed request")
	}
	if !maps.Equal(before, m.Notification.Attributes) {
		t.Fatal("sender changed the attributes of the reader")
	}

	m.Notification.Type = notify.JobFailed
	if !bytes.Contains(encoded(t, m.Notification), []byte(`"sourceUnitId":"SourceCanary"`)) {
		t.Error("a job notification lost its attribute")
	}
}
