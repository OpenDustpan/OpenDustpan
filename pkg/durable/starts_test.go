package durable_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/durable"
)

func TestStartSubscription(t *testing.T) {
	t.Parallel()
	var local, remote durable.Starts
	signals, stop := local.Subscribe([]durable.Kind{"a", "b"})
	remote.Publish("a")
	local.Publish("c")
	select {
	case <-signals:
		t.Fatal("another store or kind signaled the subscription")
	default:
	}
	local.Publish("a")
	local.Publish("b")
	select {
	case <-signals:
	default:
		t.Fatal("missing signal")
	}
	stop()
	local.Publish("a")
	local.Publish("b")
	select {
	case <-signals:
		t.Fatal("duplicate signal or subscription still active")
	default:
	}
}
