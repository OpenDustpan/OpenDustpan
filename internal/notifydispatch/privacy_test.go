package notifydispatch_test

import (
	"context"
	"maps"
	"testing"

	"opendustpan.org/opendustpan/pkg/notify"
)

// attributeStore supplies the pending notification type at fetch time.
// The dispatcher must protect it before the type has a publisher.
type attributeStore struct {
	notifStore

	kind  notify.Type
	attrs map[string]string
}

func (s attributeStore) Notification(ctx context.Context, scope notify.Scope, id string) (notify.Notification, error) {
	n, err := s.notifStore.Notification(ctx, scope, id)
	if err != nil {
		return notify.Notification{}, err
	}
	n.Type, n.Attributes = s.kind, s.attrs
	return n, nil
}

type attributeReader struct{ notify.Reader }

func (r attributeReader) CanRead(ctx context.Context, id string, n notify.Notification) (bool, error) {
	if n.Type == "trigger.delivery-delayed" && n.Attributes["sourceUnitId"] != "private-canary" {
		return false, nil
	}
	return r.Reader.CanRead(ctx, id, n)
}

func TestSenderAttributes(t *testing.T) {
	t.Parallel()
	for _, kind := range []notify.Type{"trigger.delivery-delayed", notify.JobFailed} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.seed()
			attrs := map[string]string{"sourceUnitId": "private-canary", "wait": "public-canary"}
			want := maps.Clone(attrs)
			r.st = attributeStore{notifStore: r.st, kind: kind, attrs: attrs}
			r.reader = attributeReader{Reader: r.reader}
			rec := newRecorder()
			r.senders = webhookSenders(fakeSender{err: nil, rec: rec})
			r.runOnce()

			got := rec.all()
			if len(got) != 1 || got[0].Notification.Type != kind {
				t.Fatal("want one send of the fetched notification")
			}
			if !maps.Equal(attrs, want) {
				t.Fatal("delivery changed the stored attributes")
			}
			if kind == "trigger.delivery-delayed" {
				delete(want, "sourceUnitId")
			}
			if !maps.Equal(got[0].Notification.Attributes, want) {
				t.Error("wrong attributes at the sender boundary")
			}
		})
	}
}
