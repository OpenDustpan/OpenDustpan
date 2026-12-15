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
		now := time.Unix(0, 0)
		if !l.allow("a", now) || !l.allow("b", now) {
			t.Fatal("first request refused")
		}
		<-time.NewTimer(time.Minute).C
		now = now.Add(time.Minute)
		if !l.allow("b", now) {
			t.Fatal("new window refused")
		}
		<-time.NewTimer(4 * time.Minute).C
		synctest.Wait()
		l.mu.Lock()
		onlyB := len(l.windows) == 1 && l.windows["b"] != nil
		l.mu.Unlock()
		if !onlyB {
			t.Fatal("only b should remain")
		}
		<-time.NewTimer(time.Minute).C
		synctest.Wait()
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.windows) != 0 {
			t.Fatal("idle key retained")
		}
	})
}
