package outputsharesvc_test

import (
	"errors"
	"reflect"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/outputshare"
)

func TestCheckerAuditStoreOutage(t *testing.T) {
	t.Parallel()
	f := newJobReadFixture(t)
	f.audit.err = errPort
	for _, missing := range []bool{false, true} {
		f.rules.missing = missing
		dec, err := f.checker.CheckRead(t.Context(), &f.request)
		if !errors.Is(err, outputsharesvc.ErrJobReadAudit) ||
			!reflect.DeepEqual(dec, outputshare.Decision{Kind: "", Rules: nil, Secrets: false}) {
			t.Fatalf("read with missing rule %t and failed audit = %+v, %v", missing, dec, err)
		}
	}
}
