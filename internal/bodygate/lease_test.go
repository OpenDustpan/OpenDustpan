package bodygate_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/bodygate"
)

// open reserves n bytes for a request of owner with an empty body, as if they arrived.
func open(t *testing.T, g *bodygate.Gate, owner string, n int64) (*bodygate.Lease, error) {
	t.Helper()

	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(""))

	lease, err := g.Open(httptest.NewRecorder(), r, owner, n)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}

	if err := lease.Charge(n); err != nil {
		return nil, fmt.Errorf("charge: %w", err)
	}

	return lease, nil
}

// TestOpenForEachCaller proves that one caller cannot use the whole gate, that the
// others still get their part, and that callers with no name share one part.
func TestOpenForEachCaller(t *testing.T) {
	t.Parallel()

	g := bodygate.New(100)

	for _, tc := range []struct {
		owner string
		n     int64
		want  error
	}{
		{owner: "a", n: 30, want: nil},
		{owner: "a", n: 21, want: bodygate.ErrOwnerFull},
		{owner: "", n: 30, want: nil},
		{owner: "", n: 31, want: bodygate.ErrOwnerFull},
		{owner: "unknown caller", n: 40, want: nil},
		{owner: "b", n: 1, want: bodygate.ErrFull},
		{owner: "b", n: -1, want: bodygate.ErrFull},
		{owner: "b", n: 0, want: nil},
	} {
		if _, err := open(t, g, tc.owner, tc.n); !errors.Is(err, tc.want) {
			t.Errorf("Open(%q, %d) = %v, want %v", tc.owner, tc.n, err, tc.want)
		}
	}
}

func TestLeaseGrowFits(t *testing.T) {
	t.Parallel()

	gate := bodygate.New(10 << 20)

	lease, err := open(t, gate, "a", 1<<20)
	if err != nil {
		t.Fatal("Open refused 1 MiB in a 10 MiB gate")
	}

	defer lease.Release()

	if !lease.Grow(2 << 20) {
		t.Fatal("Grow refused 2 MiB in a 10 MiB gate")
	}

	if got := lease.Held(); got != 3<<20 {
		t.Fatalf("Held() = %d, want %d", got, 3<<20)
	}

	if got := gate.InFlight(); got != 3<<20 {
		t.Fatalf("InFlight() = %d, want %d", got, 3<<20)
	}
}

func TestLeaseGrowWithoutRoom(t *testing.T) {
	t.Parallel()

	gate := bodygate.New(2 << 20)

	lease, err := open(t, gate, "a", 1<<20)
	if err != nil {
		t.Fatal("Open refused 1 MiB in a 2 MiB gate")
	}

	defer lease.Release()

	if lease.Grow(2 << 20) {
		t.Fatal("Grow accepted 2 MiB in a gate with 1 MiB left")
	}

	if got := lease.Held(); got != 1<<20 {
		t.Fatalf("Held() = %d, want %d after a refused Grow", got, 1<<20)
	}

	if got := gate.InFlight(); got != 1<<20 {
		t.Fatalf("InFlight() = %d, want %d after a refused Grow", got, 1<<20)
	}
}

func TestLeaseReleaseFreesAll(t *testing.T) {
	t.Parallel()

	gate := bodygate.New(10 << 20)

	lease, err := open(t, gate, "a", 1<<20)
	if err != nil {
		t.Fatal("Open refused 1 MiB in a 10 MiB gate")
	}

	if !lease.Grow(2 << 20) {
		t.Fatal("Grow refused 2 MiB in a 10 MiB gate")
	}

	lease.Release()

	if got := gate.InFlight(); got != 0 {
		t.Fatalf("InFlight() = %d after Release, want 0", got)
	}

	lease.Release()

	if got := gate.InFlight(); got != 0 {
		t.Fatalf("InFlight() = %d after a second Release, want 0", got)
	}
}

func TestLeaseGrowAfterRelease(t *testing.T) {
	t.Parallel()

	gate := bodygate.New(10 << 20)

	lease, err := open(t, gate, "a", 1<<20)
	if err != nil {
		t.Fatal("Open refused 1 MiB in a 10 MiB gate")
	}

	lease.Release()

	if lease.Grow(1) {
		t.Fatal("Grow after Release accepted, want false")
	}

	if got := gate.InFlight(); got != 0 {
		t.Fatalf("InFlight() = %d, want 0", got)
	}
}

func TestLeaseGrowNegative(t *testing.T) {
	t.Parallel()

	gate := bodygate.New(10 << 20)

	lease, err := open(t, gate, "a", 1<<20)
	if err != nil {
		t.Fatal("Open refused 1 MiB in a 10 MiB gate")
	}

	defer lease.Release()

	if lease.Grow(-1) {
		t.Fatal("Grow(-1) accepted, want false")
	}

	if got := lease.Held(); got != 1<<20 {
		t.Fatalf("Held() = %d, want %d after Grow(-1)", got, 1<<20)
	}
}

func TestLeaseConcurrentGrowRelease(t *testing.T) {
	t.Parallel()

	gate := bodygate.New(64 << 20)

	var wg sync.WaitGroup

	for i := range 32 {
		wg.Go(func() {
			lease, err := open(t, gate, strconv.Itoa(i), 1<<20)
			if err != nil {
				t.Error("Open refused 1 MiB in a 64 MiB gate")

				return
			}

			if !lease.Grow(1 << 20) {
				t.Error("Grow refused 1 MiB in a 64 MiB gate")
				lease.Release()

				return
			}

			lease.Release()
		})
	}

	wg.Wait()

	if got := gate.InFlight(); got != 0 {
		t.Fatalf("InFlight() = %d after 32 growers, want 0", got)
	}
}
