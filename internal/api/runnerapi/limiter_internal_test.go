package runnerapi

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestIdleLimiterEntryEvicted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLimiter(1)
		if !l.allow("a", time.Now()) || !l.allow("b", time.Now()) {
			t.Fatal("first request refused")
		}
		<-time.After(time.Minute)
		if !l.allow("b", time.Now()) {
			t.Fatal("new window refused")
		}
		<-time.After(4 * time.Minute)
		synctest.Wait()
		l.mu.Lock()
		onlyB := len(l.windows) == 1 && l.windows["b"] != nil
		l.mu.Unlock()
		if !onlyB {
			t.Fatal("only b should remain")
		}
		<-time.After(time.Minute)
		synctest.Wait()
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.windows) != 0 {
			t.Fatal("idle key retained")
		}
	})
}
