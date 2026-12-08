//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

const (
	// grantExpiryAhead is how far after the grant of the namespace admin the
	// expiring grant ends. The server gives the base time, so the step reads
	// no clock of its own. The time covers the sign-in of the two people.
	grantExpiryAhead = 15 * time.Second
	// grantExpirySweepLimit is how long the step waits for the sweep to end
	// the grant. The sweep runs each minute.
	grantExpirySweepLimit = 150 * time.Second
	// grantExpiryPoll is the pause between two reads of the access review.
	grantExpiryPoll = 2 * time.Second
)

// expiryGrant is the part of the answer of a new grant that the step reads.
type expiryGrant struct {
	ID        string `json:"id"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

// expiryReviewRow is the part of an access-review row that the step reads.
type expiryReviewRow struct {
	RevokedAtMs      *int64 `json:"revokedAtMs"`
	EffectiveUntilMs *int64 `json:"effectiveUntilMs"`
	GrantID          string `json:"grantID"`
}

// expiryReview is the part of an access-review page that the step reads.
type expiryReview struct {
	Grants     []expiryReviewRow `json:"grants"`
	NextCursor string            `json:"nextCursor"`
}

// TestGrantExpiry proves the expiry of a grant on a server of each store over
// TLS. The namespace admin makes a grant with an expiry two seconds ahead. The
// holder reads the access review of the namespace while the grant lives, and
// gets 403 access.denied after the expiry, before the sweep runs. After the
// sweep, the access review of the admin shows the end of the grant at its
// expiry. The last step needs E2E_SERVER=binary, because only the binary runs
// the sweep together with the sign-in.
func TestGrantExpiry(t *testing.T) {
	t.Parallel()

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			runGrantExpiryOnStore(t, db)
		})
	}
}

// runGrantExpiryOnStore runs the steps of TestGrantExpiry on one store.
func runGrantExpiryOnStore(t *testing.T, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, e2e.NoCLI(), store)

	checkReady(ctx, t, env)

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces", `{"name":"expiry"}`, http.StatusCreated,
	}, nil)

	dana := expiryPerson(ctx, t, env, "dana")
	erin := expiryPerson(ctx, t, env, "erin")

	// The namespace admin holds the admin role on the namespace only.
	var adminGrant expiryGrant

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/expiry/grants",
		`{"subject":"principal:` + dana.ID + `","role":"admin"}`, http.StatusCreated,
	}, &adminGrant)

	// The time of the server, from the answer, is the base of every time of
	// the step.
	serverNow, err := time.Parse(time.RFC3339Nano, adminGrant.CreatedAt)
	if err != nil {
		t.Fatalf("grant createdAt = %q: %v", adminGrant.CreatedAt, err)
	}

	// Access tokens and the console session exist before the grant, so that
	// the first read of the holder comes before the expiry.
	adminToken := env.PersonalToken(ctx, t, dana.ID, "expiry-admin").Secret
	holderToken := env.PersonalToken(ctx, t, erin.ID, "expiry-holder").Secret
	adminSession := env.FreshSession(ctx, t, dana.ID)

	beforeMs := serverNow.UnixMilli() - 1

	grant, expiry := makeExpiringGrant(t, adminSession, erin.ID, serverNow)

	expiryReadReview(ctx, t, env, holderToken, http.StatusOK)

	waitForExpiry(ctx, t)

	body := expiryReadReview(ctx, t, env, holderToken, http.StatusForbidden)
	if !strings.Contains(body, "access.denied") {
		t.Fatalf("read after the expiry = %s, want the code access.denied", body)
	}

	// The in-process server of a sign-in env serves the handler only, and the
	// sweep runs in Server.Run. The binary runs the sweep.
	if !e2e.UseBinaryServer() {
		t.Log("the sweep step needs E2E_SERVER=binary: the in-process sign-in server runs no sweep")

		return
	}

	checkExpiryReview(ctx, t, env, adminToken, expiryReviewWant{
		grantID: grant.ID, subject: "principal:" + erin.ID, beforeMs: beforeMs, untilMs: expiry.UnixMilli(),
	})
}

// expiryPerson makes the person name, who can sign in with the test provider.
func expiryPerson(ctx context.Context, t *testing.T, env *e2e.Env, name string) e2ePrincipal {
	t.Helper()

	var out e2ePrincipal

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject(name) + `","kind":"person"}`, http.StatusCreated,
	}, &out)

	return out
}

// makeExpiringGrant makes an auditor grant for the person principalID with
// the console session of the namespace admin. A grant needs a fresh
// authentication, so an access token cannot make it. It returns the grant and
// its expiry, which the answer must show at the same millisecond.
func makeExpiringGrant(
	t *testing.T, session func(e2e.SessionRequest) (int, string), principalID string, base time.Time,
) (expiryGrant, time.Time) {
	t.Helper()

	expiry := base.Add(grantExpiryAhead).UTC().Truncate(time.Millisecond)

	status, answer := session(e2e.SessionRequest{
		Method: http.MethodPost,
		Path:   "/api/server/namespaces/expiry/grants",
		Body: `{"subject":"principal:` + principalID + `","role":"auditor","expiresAt":"` +
			expiry.Format(time.RFC3339Nano) + `"}`,
	})
	if status != http.StatusCreated {
		t.Fatalf("make the grant with an expiry = %d, want 201 (%s)", status, answer)
	}

	var grant expiryGrant
	if err := json.Unmarshal([]byte(answer), &grant); err != nil || grant.ID == "" {
		t.Fatalf("decode the grant %q: %v", answer, err)
	}

	got, err := time.Parse(time.RFC3339Nano, grant.ExpiresAt)
	if err != nil || !got.Equal(expiry) {
		t.Fatalf("grant expiresAt = %q (%v), want %s", grant.ExpiresAt, err, expiry.Format(time.RFC3339Nano))
	}

	return grant, expiry
}

// expiryReadReview reads the access review of the namespace with the token
// and fails unless the status is want. It returns the body.
func expiryReadReview(ctx context.Context, t *testing.T, env *e2e.Env, token string, want int) string {
	t.Helper()

	status, body, err := env.ServerAPIStatusAs(
		ctx, token, http.MethodGet, "/api/server/namespaces/expiry/access-review?limit=1", "",
	)
	if err != nil || status != want {
		t.Fatalf("GET access-review = %d, %v (%s), want %d", status, err, body, want)
	}

	return body
}

// waitForExpiry waits for the time that the expiry needs at most: the whole
// time ahead, and a margin.
func waitForExpiry(ctx context.Context, t *testing.T) {
	t.Helper()

	timer := time.NewTimer(grantExpiryAhead + 250*time.Millisecond)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatalf("wait for the expiry: %v", ctx.Err())
	}
}

// expiryReviewWant is the row that the history of the admin must show.
type expiryReviewWant struct {
	grantID  string
	subject  string
	beforeMs int64
	untilMs  int64
}

// checkExpiryReview reads the history of the holder until the sweep has ended
// the grant, and fails unless the row shows the expiry as its end. The sweep
// runs each minute, so the read repeats until the limit.
func checkExpiryReview(ctx context.Context, t *testing.T, env *e2e.Env, token string, want expiryReviewWant) {
	t.Helper()

	ctx, cancel := context.WithTimeout(ctx, grantExpirySweepLimit)
	defer cancel()

	var last string

	for ctx.Err() == nil {
		body, ended := expiryReviewEnded(ctx, t, env, token, want)
		if ended {
			return
		}

		last = body

		timer := time.NewTimer(grantExpiryPoll)

		select {
		case <-timer.C:
		case <-ctx.Done():
		}

		timer.Stop()
	}

	t.Fatalf("the sweep did not end grant %s within %s: %s", want.grantID, grantExpirySweepLimit, last)
}

// expiryReviewEnded reads the history once. It returns the body, and true when
// the row of the grant shows its end. It fails the test when the end is not
// the expiry.
func expiryReviewEnded(
	ctx context.Context, t *testing.T, env *e2e.Env, token string, want expiryReviewWant,
) (string, bool) {
	t.Helper()

	query := url.Values{
		"subject": {want.subject},
		"from":    {strconv.FormatInt(want.beforeMs, 10)},
		"to":      {strconv.FormatInt(want.untilMs+1000, 10)},
	}

	body := expiryReadReviewQuery(ctx, t, env, token, query)

	var page expiryReview
	if err := json.Unmarshal([]byte(body), &page); err != nil {
		t.Fatalf("decode the access review %q: %v", body, err)
	}

	for i := range page.Grants {
		row := &page.Grants[i]
		if row.GrantID != want.grantID || row.RevokedAtMs == nil || row.EffectiveUntilMs == nil {
			continue
		}

		if *row.EffectiveUntilMs != want.untilMs || *row.RevokedAtMs != want.untilMs {
			t.Fatalf("row of the expired grant = revoked %d until %d, want both %d",
				*row.RevokedAtMs, *row.EffectiveUntilMs, want.untilMs)
		}

		return body, true
	}

	return body, false
}

// expiryReadReviewQuery reads the access review of the namespace with query
// and the token, and fails unless it answers 200.
func expiryReadReviewQuery(
	ctx context.Context, t *testing.T, env *e2e.Env, token string, query url.Values,
) string {
	t.Helper()

	path := "/api/server/namespaces/expiry/access-review?" + query.Encode()

	status, body, err := env.ServerAPIStatusAs(ctx, token, http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v (%s), want 200", path, status, err, body)
	}

	return body
}
