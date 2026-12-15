package dustpan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/authgate/authgatetest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/store/storefault"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// Hide the optional count while keeping the other ports of the store.
type withoutRowCount struct {
	*sqlite.Store

	CountNameLockRows bool
}

type nameLockScrapeCase struct {
	name            string
	hide, anonymous bool
}

func TestNameLockGaugeScrape(t *testing.T) {
	t.Parallel()
	for _, tc := range []nameLockScrapeCase{
		{name: "three counts", hide: false, anonymous: false},
		{name: "store without the port", hide: true, anonymous: false},
		{name: "no token", hide: false, anonymous: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkNameLockScrape(t, tc)
		})
	}
}

func checkNameLockScrape(t *testing.T, tc nameLockScrapeCase) {
	t.Helper()

	st, blobs, authn := requireServerPorts(t)
	authgatetest.AddNameRows(t, st)
	opts := fullServerOptions(t, st, blobs, authn)
	if tc.hide {
		opts = append(
			opts,
			dustpan.WithNamespaceStore(&withoutRowCount{Store: st, CountNameLockRows: false}),
		)
	}
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	h := startedHandler(t, srv)
	if tc.anonymous {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/metrics", http.NoBody)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "dustpan_name_locks") {
			t.Fatalf("anonymous scrape = %d, %s", rec.Code, rec.Body)
		}
		return
	}
	body := blobPurgeMetricsBody(t, h)
	if tc.hide {
		if strings.Contains(body, "dustpan_name_locks") {
			t.Error("name lock families without the port")
		}
		return
	}
	if !strings.Contains(body, "\ndustpan_name_locks 3\n") ||
		!strings.Contains(body, "\ndustpan_name_locks_read_errors_total 0\n") {
		t.Error("want three name lock rows and no read errors")
	}
}

// Keep all server ports and send only the count through the fault wrapper.
type faultRowCount struct {
	*sqlite.Store

	faults *storefault.Store
}

func (s *faultRowCount) CountNameLockRows(ctx context.Context) (int64, error) {
	return s.faults.CountNameLockRows(ctx)
}

func TestNameLockGaugeReadFailure(t *testing.T) {
	t.Parallel()

	st, blobs, authn := requireServerPorts(t)
	authgatetest.AddNameRows(t, st)
	faults, err := storefault.New(
		st,
		storefault.Fault{Method: "CountNameLockRows", Call: 0, Kind: storefault.KindFail, Err: nil, Delay: 0},
	)
	if err != nil {
		t.Fatal(err)
	}

	opts := append(
		fullServerOptions(t, st, blobs, authn),
		dustpan.WithNamespaceStore(&faultRowCount{Store: st, faults: faults}),
	)
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}

	body := blobPurgeMetricsBody(t, startedHandler(t, srv))
	if !strings.Contains(body, "\ndustpan_name_locks 0\n") ||
		!strings.Contains(body, "\ndustpan_name_locks_read_errors_total 1\n") {
		t.Error("want zero rows and one read error")
	}
}
