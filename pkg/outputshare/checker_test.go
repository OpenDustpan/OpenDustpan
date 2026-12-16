package outputshare_test

import (
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/pkg/audit"
)

// checkerPorts supplies every port except the state reader. Construction
// must refuse the missing reader before it calls any other port.
type checkerPorts struct {
	outputsharesvc.Authorizer
	outputsharesvc.NamespaceReader
	audit.Store
}

func TestNewChecker_NilPort(t *testing.T) {
	t.Parallel()
	ports := new(checkerPorts)
	checker, err := outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		JobReads: nil, Authorizer: ports, States: nil, Namespaces: ports, Audit: ports,
		Logger: slog.New(slog.DiscardHandler), Now: nil,
	})
	if checker != nil || !errors.Is(err, outputsharesvc.ErrMissingDependency) {
		t.Fatalf("NewChecker without states returned %v, %v", checker, err)
	}
}
