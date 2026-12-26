package notifications_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// keyWire is the answer of an added signing key.
type keyWire struct {
	ID         string `json:"id"`
	SigningKey string `json:"signingKey"`
}

// keyListWire is the part of a sink answer that lists its signing keys.
type keyListWire struct {
	SigningKeys []keyWire `json:"signingKeys"`
}

// keysOf returns the signing keys that a read of the sink id answers.
func (f fixture) keysOf(t *testing.T, id string) []keyWire {
	t.Helper()

	got := f.do(t, get("reader", base+"/"+id))
	wantCode(t, "read", got, http.StatusOK)

	return decode[keyListWire](t, got).SigningKeys
}

// wantKeys fails unless the sink id has the signing keys want, in order.
func (f fixture) wantKeys(t *testing.T, id string, want ...string) {
	t.Helper()

	keys := f.keysOf(t, id)

	got := make([]string, 0, len(keys))
	for _, k := range keys {
		got = append(got, k.ID)
	}

	if !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
}

func TestSigningKeyRotation(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	s := f.makeWebhook(t)
	keysPath := base + "/" + s.ID + "/signing-keys"

	before := f.keysOf(t, s.ID)
	if len(before) != 1 || before[0].ID == "" || before[0].SigningKey != "" {
		t.Fatalf("keys of a new sink = %+v, want one ID and no value", before)
	}

	only := f.do(t, send("admin", http.MethodDelete, keysPath+"/"+before[0].ID, ""))
	wantRefusal(t, only, http.StatusConflict, "sink.signing-key-last")

	first := f.do(t, keyed(send("admin", http.MethodPost, keysPath, ""), "rotate-1"))
	wantCode(t, "add", first, http.StatusCreated)

	added := decode[keyWire](t, first)
	if !hex64.MatchString(added.SigningKey) || added.SigningKey == s.SigningKey ||
		first.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("added = %s, want a new signing key and no cache", first.body)
	}

	// A replay names the key by its ID and never answers its value.
	again := f.do(t, keyed(send("admin", http.MethodPost, keysPath, ""), "rotate-1"))
	wantRefusal(t, again, http.StatusConflict, "request.idempotency-key-replayed-secret")

	if !strings.Contains(again.body, added.ID) || strings.Contains(again.body, added.SigningKey) {
		t.Fatalf("replay = %s, want the ID of the key and no value", again.body)
	}

	wantRefusal(t, f.do(t, send("admin", http.MethodPost, keysPath, "")), http.StatusConflict, "sink.signing-key-limit")
	f.wantKeys(t, s.ID, before[0].ID, added.ID)

	wantRefusal(t, f.do(t, send("admin", http.MethodDelete, keysPath+"/itm-none", "")), http.StatusNotFound,
		"sink.signing-key-not-found")
	wantCode(t, "delete the old key", f.do(t, send("admin", http.MethodDelete, keysPath+"/"+before[0].ID, "")),
		http.StatusNoContent)

	f.wantKeys(t, s.ID, added.ID)

	f.checkKeyHidden(t, s, added)
}

// checkKeyHidden checks that no read, audit entry, log line or stored item
// holds the added key.
func (f fixture) checkKeyHidden(t *testing.T, s sinkWire, added keyWire) {
	t.Helper()

	entries := f.sinkEntries(t)
	shown := append(make([]string, 0, len(entries)+3),
		f.logs.String(), f.do(t, get("reader", base)).body, f.do(t, get("reader", base+"/"+s.ID)).body)

	if len(entries) != 3 {
		t.Errorf("audit entries = %d, want the create, the add and the delete", len(entries))
	}

	for i := range entries {
		shown = append(shown, fmt.Sprintf("%+v", entries[i]))
	}

	for _, text := range shown {
		if strings.Contains(text, added.SigningKey) || strings.Contains(text, s.SigningKey) {
			t.Error("a read, an audit entry or a log line holds a signing key")
		}
	}

	sealed, err := f.store.NotificationSinks().SinkSecrets(t.Context(), f.scope(t), s.ID)
	if err != nil || len(sealed) != 2 {
		t.Fatalf("stored secrets = %d (%v), want the URL and one key", len(sealed), err)
	}

	requireSealed(t, sealed, added.SigningKey)
}

func TestSigningKeyOfAChatDestination(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	made := f.do(t, send("admin", http.MethodPost, base, chatBody(t, "Ops chat")))
	wantCode(t, "create", made, http.StatusCreated)

	id := decode[sinkWire](t, made).ID
	if keys := f.keysOf(t, id); len(keys) != 0 {
		t.Errorf("a chat destination lists the keys %+v, want none", keys)
	}

	wantRefusal(t, f.do(t, send("admin", http.MethodPost, base+"/"+id+"/signing-keys", "")),
		http.StatusUnprocessableEntity, "sink.no-signing-keys")
}

// wantRefusal fails unless got has the status and the error code.
func wantRefusal(t *testing.T, got response, status int, code string) {
	t.Helper()

	if got.code != status || !strings.Contains(got.body, `"`+code+`"`) {
		t.Fatalf("answer = %d %s, want %d %s", got.code, got.body, status, code)
	}
}
