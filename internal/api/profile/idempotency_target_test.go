package profile_test

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
)

// swappingRecords runs swap one time after the server read the ID of the profile and
// before the write.
type swappingRecords struct {
	idempotency.Store

	swap *func()
}

func (s swappingRecords) Begin(
	ctx context.Context, ref idempotency.Ref, material []byte, now time.Time, opts ...idempotency.BeginOption,
) (idempotency.Result, error) {
	if swap := *s.swap; swap != nil {
		*s.swap = nil

		swap()
	}

	return s.Store.Begin(ctx, ref, material, now, opts...)
}

// TestAKeyOnAProfileWritesOnlyToTheProfileItRead deletes the profile of a write with a
// key, and makes a new one with the name, after the server read the ID and before it
// writes. The write answers 404 and the new profile does not change.
func TestAKeyOnAProfileWritesOnlyToTheProfileItRead(t *testing.T) {
	t.Parallel()

	target := base + "/deploy"
	calls := map[string]request{
		"absent": send("admin", http.MethodDelete, target, ""),
		"delete": send("admin", http.MethodDelete, target, ""),
		"tag":    send("admin", http.MethodPut, target+"/tags/prod", `{"revision":1}`),
		"open":   send("admin", http.MethodPost, target+"/open", `{"consumer":"api"}`),
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var swap func()

			f := buildFixture(t, func(t *testing.T, store *sqlite.Store, clock *testClock) *idempotent.Middleware {
				t.Helper()

				idem, err := idempotent.New(idempotent.Config{
					Store:  swappingRecords{Store: store.Idempotency(idempotencytest.TestWrapper(t, 1)), swap: &swap},
					Logger: slog.New(slog.DiscardHandler), Now: clock.Now, MaxBodyBytes: 1 << 20,
				})
				if err != nil {
					t.Fatalf("idempotency middleware: %v", err)
				}

				return idem
			})

			if name != "absent" {
				f.create(t, "deploy", minimalDoc)
			}

			var next profileWire

			swap = func() {
				if name != "absent" {
					wantCode(t, "delete", f.do(t, send("admin", http.MethodDelete, target, "")), http.StatusNoContent)
				}
				next = f.create(t, "deploy", minimalDoc)
			}

			wantCode(t, "the write", f.do(t, keyed(call, "k")), http.StatusNotFound)

			got := f.do(t, get("admin", target))
			wantCode(t, "read the new profile", got, http.StatusOK)

			if etag := got.header.Get("ETag"); etag != next.ETag {
				t.Errorf("the ETag of the new profile = %s, want %s", etag, next.ETag)
			}

			wantCode(t, "the tag", f.do(t, get("admin", target+"/tags/prod")), http.StatusNotFound)
		})
	}
}

// TestAKeyOfADeleteByNameReplays proves that a client that lost the answer of a delete by
// name gets it again while no profile has the name, and never for a new profile.
func TestAKeyOfADeleteByNameReplays(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.create(t, "deploy", minimalDoc)

	call := keyed(send("admin", http.MethodDelete, base+"/deploy", ""), "k")
	wantCode(t, "delete", f.do(t, call), http.StatusNoContent)

	again := f.do(t, call)
	if again.code != http.StatusNoContent || again.header.Get("Idempotent-Replayed") != "true" {
		t.Errorf("the delete again = %d %s, want a replay", again.code, again.body)
	}

	f.create(t, "deploy", minimalDoc)

	reused := f.do(t, call)
	wantCode(t, "the delete on a new profile", reused, http.StatusUnprocessableEntity)

	if !strings.Contains(reused.body, errcode.RequestIdempotencyKeyReused) {
		t.Errorf("the refusal = %s, want %s", reused.body, errcode.RequestIdempotencyKeyReused)
	}

	wantCode(t, "the new profile", f.do(t, get("admin", base+"/deploy")), http.StatusOK)
}
