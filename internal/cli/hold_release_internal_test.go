package cli

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/servertext"
)

func holdCase() (HoldPrompt, HoldPreview) {
	p := HoldPrompt{
		DeletedAt: time.Time{},
		Namespace: "acme",
		UnitID:    "ws-1",
		Reason:    "verified with operator",
		Yes:       false,
	}
	at := time.Unix(1, 0)
	return p, HoldPreview{Namespace: p.Namespace, UnitID: p.UnitID, Holds: []HoldOpening{
		{Job: "job-a", Reason: changehold.OpenLeaseEnded, OpenedAt: at},
		{Job: "job-b", Reason: changehold.OpenRestored, OpenedAt: at},
		{Job: "job-a", Reason: changehold.OpenCanceled, OpenedAt: at},
	}}
}

func TestHoldPromptShowsEveryPhaseAndNamesEachJobOnce(t *testing.T) {
	t.Parallel()
	for _, yes := range []bool{false, true} {
		p, preview := holdCase()
		p.Yes = yes
		var out strings.Builder
		var input io.Reader
		if !yes {
			input = strings.NewReader("yes\r\n")
		}
		// A person must see the question before execute flushes its writer at exit.
		req, err := p.Confirm(preview, input, servertext.NewWriter(&out, servertext.New()))
		if err != nil || !slices.Equal(req.Jobs, []string{"job-a", "job-b"}) || req.Reason != p.Reason {
			t.Fatalf("release %#v, error %v", req, err)
		}
		text := out.String()
		if strings.Count(text, "job-a") != 2 || !strings.Contains(text, "job-b") ||
			!strings.Contains(text, "1970-01-01T00:00:01Z") || !strings.Contains(text, "acme/ws-1") ||
			strings.Contains(text, "Type yes") == yes || strings.Contains(text, p.Reason) {
			t.Fatalf("unexpected preview %q", text)
		}
	}
}

type shortHoldWriter struct{}

func (shortHoldWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestHoldPromptNeverConfirmsAnIncompleteDisplay(t *testing.T) {
	t.Parallel()
	p, preview := holdCase()
	for _, answer := range []string{"", "yes", "yes please\n", "no\nyes\n", "y\n"} {
		req, err := p.Confirm(preview, strings.NewReader(answer), io.Discard)
		if !errors.Is(err, errHoldNotConfirmed) || len(req.Jobs) != 0 {
			t.Fatalf("answer %q: %v", answer, err)
		}
	}
	p.Yes = true
	if req, err := p.Confirm(preview, nil, shortHoldWriter{}); !errors.Is(err, io.ErrShortWrite) || len(req.Jobs) != 0 {
		t.Fatalf("short write: %v", err)
	}
}

func TestHoldPromptValidatesBeforeDisplay(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(*HoldPrompt, *HoldPreview){
		"namespace":      func(_ *HoldPrompt, v *HoldPreview) { v.Namespace = "elsewhere" },
		"unit":           func(_ *HoldPrompt, v *HoldPreview) { v.UnitID = "ws-other" },
		"empty":          func(_ *HoldPrompt, v *HoldPreview) { v.Holds = nil },
		"hidden":         func(_ *HoldPrompt, v *HoldPreview) { v.Holds[2].Job = "job-a\njob-b" },
		"unknown":        func(_ *HoldPrompt, v *HoldPreview) { v.Holds[1].Reason = "bad" },
		"missing time":   func(_ *HoldPrompt, v *HoldPreview) { v.Holds[0].OpenedAt = time.Time{} },
		"missing reason": func(p *HoldPrompt, _ *HoldPreview) { p.Reason = " " },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, v := holdCase()
			p.Yes = true
			damage(&p, &v)
			var out strings.Builder
			if req, err := p.Confirm(v, nil, &out); err == nil || len(req.Jobs) != 0 || out.Len() != 0 {
				t.Fatalf("invalid input produced output or release, error %v", err)
			}
		})
	}
}

func TestHoldPromptPostsOnce(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNoContent, http.StatusConflict} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			p, v := holdCase()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				b, err := io.ReadAll(r.Body)
				const expected = `{"jobs":["job-a","job-b"],"reason":"verified with operator"}`
				if err != nil || string(b) != expected || r.Method != http.MethodPost ||
					r.URL.Path != "/api/dustpan/v1/namespaces/acme/units/ws-1/change-hold/release" {
					t.Errorf("wrong release request: %s %s, error %v", r.Method, r.URL.Path, err)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			var conn inventoryConn
			conn.server = server.URL
			denied := conn.releaseHolds(t.Context(), p, v, strings.NewReader("no\n"), io.Discard)
			if !errors.Is(denied, errHoldNotConfirmed) || calls.Load() != 0 {
				t.Fatalf("unconfirmed release: %v", denied)
			}
			err := conn.releaseHolds(t.Context(), p, v, strings.NewReader("yes\n"), io.Discard)
			if calls.Load() != 1 || (err == nil) != (status == http.StatusNoContent) {
				t.Fatalf("calls %d, error %v", calls.Load(), err)
			}
		})
	}
}

func TestHoldPromptShowsOpaqueOpening(t *testing.T) {
	t.Parallel()
	p, v := holdCase()
	v.Holds[0].Reason = "unknown"
	var out strings.Builder
	req, err := p.Confirm(v, strings.NewReader("yes\n"), &out)
	if err != nil || !strings.Contains(out.String(), "unknown") || !slices.Equal(req.Jobs, []string{"job-a", "job-b"}) {
		t.Fatalf("preview %q, jobs %v, error %v", out.String(), req.Jobs, err)
	}
}
