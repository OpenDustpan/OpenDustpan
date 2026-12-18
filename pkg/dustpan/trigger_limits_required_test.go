package dustpan_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
)

// TestNewServerNeedsTriggerLimitReader proves that NewServer fails closed when
// a trigger store comes with no limit reader. The service and the HTTP
// adapter check the trigger limits before each save with that reader, so a
// server without it must not start, and must not serve the trigger API with
// one layer fewer.
func TestNewServerNeedsTriggerLimitReader(t *testing.T) {
	t.Parallel()

	st, blobs, authn := requireServerPorts(t)
	opts := append(fullServerOptions(t, st, blobs, authn), dustpan.WithTriggerStore(st.Triggers(), nil))

	_, err := dustpan.NewServer(opts...)
	if !errors.Is(err, dustpan.ErrMissingOption) {
		t.Fatalf("NewServer with no trigger limit reader: err = %v, want ErrMissingOption", err)
	}

	if !strings.Contains(err.Error(), "trigger limit reader") {
		t.Fatalf("err = %q, want it to name the trigger limit reader", err)
	}
}
