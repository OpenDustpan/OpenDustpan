//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// installMany calls Install from many goroutines at once and returns the errors.
func installMany(ctx context.Context, f *e2e.Fetcher, tool e2e.Tool, callers int) []error {
	errs := make([]error, callers)

	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			_, errs[i] = f.Install(ctx, tool, fakeVersion)
		})
	}

	wg.Wait()

	return errs
}

// refuseFirst answers the first n requests with 403 and later ones with archive.
func refuseFirst(t *testing.T, n int32, archive []byte) func(http.ResponseWriter, int32) {
	t.Helper()

	return func(w http.ResponseWriter, request int32) {
		if request <= n {
			w.WriteHeader(http.StatusForbidden)

			return
		}

		serveFull(t, w, archive)
	}
}

// Thirty tests that need one file make one series of requests.
func TestFetchSharesOneSeries(t *testing.T) {
	t.Parallel()

	const callers = 30

	archive := validArchive(t)

	tests := []struct {
		name          string
		refused       int32
		wantErr       error
		wantDownloads int32
	}{
		{name: "refused three times", refused: 3, wantErr: nil, wantDownloads: 4},
		{name: "always refused", refused: 1 << 30, wantErr: e2e.ErrUnexpectedStatus, wantDownloads: 8},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fetcher, tool, downloads := releaseWith(t, archive, "", refuseFirst(t, tc.refused, archive))
			noPause(fetcher)

			for i, err := range installMany(t.Context(), fetcher, tool, callers) {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("caller %d: got error %v, want %v", i, err, tc.wantErr)
				}
			}

			// A test that starts after the series makes no request either.
			if _, err := fetcher.Install(t.Context(), tool, fakeVersion); !errors.Is(err, tc.wantErr) {
				t.Errorf("later caller: got error %v, want %v", err, tc.wantErr)
			}

			if got := downloads.Load(); got != tc.wantDownloads {
				t.Errorf("archive requested %d times, want %d", got, tc.wantDownloads)
			}
		})
	}
}

// The waits grow and stay in the limit, and the error names the status and
// the number of tries.
func TestFetchWaits(t *testing.T) {
	t.Parallel()

	archive := validArchive(t)
	grow := []time.Duration{
		2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
		30 * time.Second, 30 * time.Second, 30 * time.Second,
	}

	tests := []struct {
		name       string
		retryAfter string
		wantWaits  []time.Duration
		wantText   string
	}{
		{name: "no header", retryAfter: "", wantWaits: grow, wantText: "403 (tries: 8, waited: 2m0s,"},
		{name: "shorter than the own wait", retryAfter: "1", wantWaits: grow, wantText: "403 (tries: 8, waited: 2m0s,"},
		{
			name: "longer than the own wait", retryAfter: "50",
			wantWaits: []time.Duration{50 * time.Second, 50 * time.Second},
			wantText:  "403 (tries: 3, waited: 1m40s, the next wait of 50s is above the limit of 2m0s)",
		},
		{
			name: "above the limit", retryAfter: "3600", wantWaits: nil,
			wantText: "403 (tries: 1, waited: 0s, the next wait of 1h0m0s is above the limit of 2m0s)",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fetcher, tool, _ := releaseWith(t, archive, "", func(w http.ResponseWriter, _ int32) {
				w.Header().Set("Retry-After", tc.retryAfter)
				w.WriteHeader(http.StatusForbidden)
			})
			waits := noPause(fetcher)

			_, err := fetcher.Install(t.Context(), tool, fakeVersion)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Errorf("got error %v, want it to hold %q", err, tc.wantText)
			}

			if !slices.Equal(*waits, tc.wantWaits) {
				t.Errorf("waits = %v, want %v", *waits, tc.wantWaits)
			}
		})
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	for value, want := range map[string]time.Duration{
		"":                     0,
		"0":                    0,
		"7":                    7 * time.Second,
		"-7":                   0,
		"soon":                 0,
		"4294967295":           24 * time.Hour,
		"99999999999999999999": 0,
		now.Add(time.Minute).Format(http.TimeFormat):     time.Minute,
		now.Add(-time.Minute).Format(http.TimeFormat):    0,
		now.Add(999 * time.Hour).Format(http.TimeFormat): 24 * time.Hour,
	} {
		if got := e2e.RetryAfter(value, now); got != want {
			t.Errorf("Retry-After %q = %s, want %s", value, got, want)
		}
	}
}

// A test that ends during a wait does not decide for the other tests.
func TestFetchCanceledSeriesIsNotKept(t *testing.T) {
	t.Parallel()

	archive := validArchive(t)
	fetcher, tool, downloads := releaseWith(t, archive, "", func(w http.ResponseWriter, n int32) {
		failFirst(archive, func(_ *testing.T, w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
		})(t, w, n)
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// The context ends in the wait and not after a time: a time can also end
	// before the wait, and the error is then the one of the request. The wait of
	// an hour cannot end first.
	e2e.SetPause(fetcher, func(ctx context.Context, _ time.Duration) error {
		cancel()

		return e2e.WaitForRetry(ctx, time.Hour)
	})

	if _, err := fetcher.Install(ctx, tool, fakeVersion); !errors.Is(err, context.Canceled) {
		t.Fatalf("got error %v, want the end of the context", err)
	}

	if _, err := fetcher.Install(t.Context(), tool, fakeVersion); err != nil {
		t.Fatalf("next caller: %v", err)
	}

	if got := downloads.Load(); got != 2 {
		t.Errorf("archive requested %d times, want 2", got)
	}
}

// A test that ends during the last request does not decide for the others either.
func TestFetchCanceledRequestIsNotKept(t *testing.T) {
	t.Parallel()

	const lastTry = 8

	archive := validArchive(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	fetcher, tool, downloads := releaseWith(t, archive, "", func(w http.ResponseWriter, n int32) {
		if n == lastTry {
			cancel()
		}

		refuseFirst(t, lastTry, archive)(w, n)
	})
	noPause(fetcher)

	if _, err := fetcher.Install(ctx, tool, fakeVersion); err == nil {
		t.Fatal("got no error from a canceled series")
	}

	if _, err := fetcher.Install(t.Context(), tool, fakeVersion); err != nil {
		t.Fatalf("next caller: %v", err)
	}

	if got := downloads.Load(); got != lastTry+1 {
		t.Errorf("archive requested %d times, want %d", got, lastTry+1)
	}
}

var errDiskFull = errors.New("no space left")

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errDiskFull }

// A failure to write the file is not a failure of the host.
func TestFetchDoesNotRetryLocalWrite(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		serveFull(t, w, []byte("archive"))
	}))
	t.Cleanup(ts.Close)

	fetcher := &e2e.Fetcher{Client: ts.Client(), CacheDir: t.TempDir()}

	again, err := e2e.FetchMayRetry(t.Context(), fetcher, ts.URL, fullDisk{})
	if !errors.Is(err, errDiskFull) || again {
		t.Errorf("got error %v, retry %t; want the error of the disk and no retry", err, again)
	}
}

// The provider mirror of each CLI call is new. The Fetcher of the installed CLI
// carries the failed downloads from one to the next.
func TestProviderMirrorSharesFailure(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(ts.Close)

	fetcher, tool, _ := release(t, validArchive(t), "")
	noPause(fetcher)

	cli, err := fetcher.Install(t.Context(), tool, fakeVersion)
	if err != nil {
		t.Fatalf("install: %v", err)
	}

	cache := t.TempDir()

	for range 3 {
		mirror := &e2e.ProviderMirror{
			Client:     ts.Client(),
			CacheDir:   cache,
			ReleaseURL: ts.URL + "/%[1]s/%[2]s/%[3]s",
			Pins: []e2e.ProviderPin{{
				Name: "fake", Version: "1.2.3",
				Sums: map[string]string{runtime.GOOS + "_" + runtime.GOARCH: sha("zip-bytes")},
			}},
		}
		e2e.SetMirrorFetcher(mirror, e2e.InstallFetcher(cli))

		if err := mirror.Fill(t.Context()); !errors.Is(err, e2e.ErrUnexpectedStatus) {
			t.Errorf("fill = %v, want ErrUnexpectedStatus", err)
		}
	}

	if got := hits.Load(); got != 8 {
		t.Errorf("provider requested %d times, want 8", got)
	}
}

// Two tests that need one plugin share its series of tries and its directory.
func TestPulumiPluginSharesFailure(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the plugin has pinned sums for Linux only")
	}

	var hits atomic.Int32

	fetcher := &e2e.Fetcher{Client: &http.Client{Transport: refuseAll{hits: &hits}}, CacheDir: t.TempDir()}
	noPause(fetcher)

	for range 3 {
		if _, err := fetcher.TerraformPlugin(t.Context()); !errors.Is(err, e2e.ErrUnexpectedStatus) {
			t.Errorf("fetch the plugin = %v, want ErrUnexpectedStatus", err)
		}
	}

	if got := hits.Load(); got != 8 {
		t.Errorf("plugin requested %d times, want 8", got)
	}

	if _, err := os.Stat(filepath.Join(fetcher.CacheDir, "pulumi-plugins")); err != nil {
		t.Errorf("the plugins have no directory of their own: %v", err)
	}
}

// refuseAll answers each request with 403 and makes no connection.
type refuseAll struct {
	hits *atomic.Int32
}

func (r refuseAll) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hits.Add(1)

	rec := httptest.NewRecorder()
	rec.WriteHeader(http.StatusForbidden)

	resp := rec.Result()
	resp.Request = req

	return resp, nil
}
