package dustpan

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// numberedRead is a read that takes one second. Its result has the number of the
// read.
type numberedRead struct {
	reads atomic.Int32
}

func (n *numberedRead) read(context.Context) (allowRead, error) {
	number := n.reads.Add(1)

	<-time.NewTimer(time.Second).C

	return allowRead{list: strconv.Itoa(int(number)), enabled: true}, nil
}

// TestSharedAllowRead sends 100 requests during a read. They share one more read,
// which begins after they came. So no request gets a value from before its start.
func TestSharedAllowRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var source numberedRead

		shared := newSharedAllowRead()
		ask := func(want string) {
			got, err := shared.do(t.Context(), source.read)
			if err != nil || got.list != want {
				t.Errorf("read = %q, %v, want %q", got.list, err, want)
			}
		}

		go ask("1")

		synctest.Wait()

		for range 100 {
			go ask("2")
		}

		synctest.Wait()

		if n := source.reads.Load(); n != 1 {
			t.Fatalf("reads at the same time = %d, want 1", n)
		}

		<-time.NewTimer(1500 * time.Millisecond).C

		// The second read runs now, so this request gets the third one.
		ask("3")

		if n := source.reads.Load(); n != 3 {
			t.Fatalf("reads = %d, want 3", n)
		}
	})
}

// drop makes a read whose result no one checks.
func drop(ctx context.Context, shared *sharedAllowRead, read func(context.Context) (allowRead, error)) {
	if _, err := shared.do(ctx, read); err != nil {
		return
	}
}

// TestSharedAllowReadOfAClientThatLeft lets the client of the shared read and one
// that waits for it go away. The one that waits gets an error at once. The read
// goes on for the others.
func TestSharedAllowReadOfAClientThatLeft(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var source numberedRead

		shared := newSharedAllowRead()
		running, stopRunning := context.WithCancel(t.Context())
		waiting, stopWaiting := context.WithCancel(t.Context())

		read := func(ctx context.Context) (allowRead, error) {
			got, err := source.read(ctx)

			return got, errors.Join(err, ctx.Err())
		}

		go drop(t.Context(), shared, read)

		synctest.Wait()

		go drop(running, shared, read)

		synctest.Wait()

		left := make(chan error, 1)

		go func() {
			_, err := shared.do(waiting, read)
			left <- err
		}()

		synctest.Wait()
		stopWaiting()
		synctest.Wait()

		select {
		case err := <-left:
			if !errors.Is(err, context.Canceled) || !errors.Is(err, namespace.ErrUnavailable) {
				t.Errorf("client that left = %v, want context.Canceled and an outage", err)
			}
		default:
			t.Error("a client that left still waits")
		}

		stopRunning()

		if got, err := shared.do(t.Context(), read); err != nil || got.list != "2" {
			t.Errorf("read = %q, %v, want 2", got.list, err)
		}
	})
}

// TestSharedAllowReadPanic checks that a panic of a read gives an error to the
// requests that wait for it, and that the next request reads again.
func TestSharedAllowReadPanic(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var source numberedRead

		shared := newSharedAllowRead()

		go drop(t.Context(), shared, source.read)

		synctest.Wait()

		go func() {
			defer func() {
				if recover() == nil {
					t.Error("the panic of the read did not reach its request")
				}
			}()

			drop(t.Context(), shared, func(context.Context) (allowRead, error) { panic("hostile") })
		}()

		synctest.Wait()

		if _, err := shared.do(t.Context(), source.read); !errors.Is(err, errAllowReadStopped) {
			t.Errorf("request that shares a panic = %v, want errAllowReadStopped", err)
		}

		if got, err := shared.do(t.Context(), source.read); err != nil || got.list != "2" {
			t.Errorf("next read = %q, %v, want 2", got.list, err)
		}
	})
}

// TestSharedAllowReadTimeout checks that a read that does not end gives an outage.
func TestSharedAllowReadTimeout(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		early, late := time.AfterFunc(allowReadTimeout-1, func() {}), time.AfterFunc(allowReadTimeout+1, func() {})

		_, err := newSharedAllowRead().do(t.Context(), func(ctx context.Context) (allowRead, error) {
			<-ctx.Done()

			return allowRead{list: "", enabled: false}, ctx.Err()
		})
		// Stop reports false for a timer that fired.
		if !errors.Is(err, namespace.ErrUnavailable) || early.Stop() || !late.Stop() {
			t.Errorf("err = %v, want an outage after %s", err, allowReadTimeout)
		}
	})
}

// TestAllowlistGateDeniesUndeclaredSettings checks that a server that does not
// declare one of the two settings denies, and does not turn the lists off.
func TestAllowlistGateDeniesUndeclaredSettings(t *testing.T) {
	t.Parallel()

	for _, d := range ipallow.SettingDeclarations() {
		t.Run(d.Key, func(t *testing.T) {
			t.Parallel()

			store := &failingSettingsStore{
				Store: nil, err: nil, failFrom: 1 << 20, calls: atomic.Int32{}, values: map[string]string{},
			}

			registry, err := setting.NewRegistry([]setting.Declaration{d})
			if err != nil {
				t.Fatalf("registry: %v", err)
			}

			gate := newTestGate(t, store)
			gate.settings = setting.NewService(store, registry, nil, nil, nil)

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/dustpan/v1/namespaces", http.NoBody)
			r.Header.Set("Authorization", "Bearer token")

			decision := gate.checker(t.Context(), r).check(t.Context(), netip.MustParseAddr("198.51.100.7"))
			if !decision.Denied {
				t.Fatalf("decision = %+v, want a denial", decision)
			}
		})
	}
}
