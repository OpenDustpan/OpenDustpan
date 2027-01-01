package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// allClassified answers that each principal has a classification.
type allClassified struct{}

func (allClassified) IsClassified(context.Context, string) (bool, error) { return true, nil }

// classStore is a namespace store that reads the classification of a principal.
type classStore struct {
	namespace.Store
	allClassified
}

// TestTriggerWiringRefusesAClassifiedSaver proves that the server gives the
// dispatcher the check of the classification.
func TestTriggerWiringRefusesAClassifiedSaver(t *testing.T) {
	t.Parallel()

	cfg := new(settings)
	cfg.triggerStore = noTriggers{Store: nil}
	cfg.triggerLimits = struct{ trigger.LimitReader }{nil}
	cfg.jobStore = plainStore{Store: nil}
	cfg.authorizer = identity.AdminOnly{}
	cfg.logger = slog.New(slog.DiscardHandler)
	ports := &triggerPorts{records: nil, entries: noAudit{Store: nil}, classes: allClassified{}}

	var (
		svc    services
		savers trigger.SaverCheck
	)

	manager, err := newTriggerManager(svc, cfg, ports, noJobStarter{Starter: nil},
		func(c trigger.DispatcherConfig) (trigger.Dispatcher, error) {
			savers = c.Savers

			return trigger.NewDispatcher(c)
		})
	if err != nil {
		t.Fatalf("newTriggerManager: %v", err)
	}

	if savers == nil {
		t.Fatal("the dispatcher got no saver check")
	}

	row := trigger.Trigger{
		ID: "trg-1", Unit: graph.Unit{Namespace: "acme", Tool: "opentofu", ID: "unit-1"}, Kind: trigger.KindSchedule,
		Frequency: trigger.Frequency{Preset: "daily", Cron: ""}, Source: graph.Unit{Namespace: "", Tool: "", ID: ""},
		Enabled: true, LastSaver: "user:ada", LastSaverID: "prn-ada", RunAsID: "", Paths: trigger.StoredPaths(""),
	}

	if err := savers.CheckStart(t.Context(), row); !errors.Is(err, trigger.ErrSaverClassified) {
		t.Errorf("start = %v, want ErrSaverClassified", err)
	}

	if manager.SaverOK(t.Context(), &row) {
		t.Error("the trigger of a classified saver needs no new save")
	}
}

// unclassedStore has the ports of the triggers and cannot read a
// classification.
type unclassedStore struct {
	namespace.Store
	principal.RecordStore
	noAudit
}
