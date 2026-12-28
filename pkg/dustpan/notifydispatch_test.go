package dustpan_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/notify"
)

type allowReader struct{}

func (allowReader) ScopeRefusal(context.Context, string, notify.Scope) (string, error) {
	return "", nil
}

func (allowReader) CanRead(_ context.Context, _ string, _ notify.Notification) (bool, error) {
	return true, nil
}

// A server with a sink store and a Reader starts the notification dispatcher
// and stops it again when the test ends.
func TestNotifyReaderOptionStartsServer(t *testing.T) {
	t.Parallel()

	sinkServer(t, dustpan.WithNotifyReader(allowReader{}))
}
