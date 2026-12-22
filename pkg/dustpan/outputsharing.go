package dustpan

import (
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/triggersvc"
	"opendustpan.org/opendustpan/pkg/outputshare"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/trigger"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// OutputSharingSettingsStore is a namespace store that also keeps the output
// sharing setting of each namespace. The SQLite and the PostgreSQL stores
// implement it. With such a store, the server serves the setting under
// /api/dustpan/v1/namespaces/{namespace}/output-sharing.
type OutputSharingSettingsStore interface {
	// OutputSharingSettings returns the port of the setting.
	OutputSharingSettings() outputshare.Settings
}

// newOutputSharingService builds the service of the output sharing setting on
// the namespace store when that store also keeps the setting. A custom store
// without it gets no service, and the server serves no setting route.
func newOutputSharingService(cfg *settings) (*outputsharesvc.Service, error) {
	source, ok := cfg.namespaceStore.(OutputSharingSettingsStore)
	if !ok {
		return nil, nil //nolint:nilnil // No setting service: the store keeps no setting.
	}

	svc, err := outputsharesvc.New(outputsharesvc.Config{
		Settings:   source.OutputSharingSettings(),
		Namespaces: cfg.namespaceStore,
		Authorizer: cfg.authorizer,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("output sharing service: %w", err)
	}

	return svc, nil
}

// newOutputStates returns the States port over the stores of both tools.
func newOutputStates(svc services) outputsharesvc.ToolStates {
	return outputsharesvc.ToolStates{
		opentofuTool: workspace.NewOutputStates(svc.workspaces),
		pulumiTool:   stack.NewOutputStates(svc.stacks, svc.updates),
	}
}

// newOutputChecker builds the checker of the read of outputs on the services
// of both tools. Each adapter that answers outputs asks it.
func newOutputChecker(cfg *settings, svc services) (*outputsharesvc.Checker, error) {
	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	checker, err := outputsharesvc.NewChecker(outputsharesvc.CheckerConfig{
		JobReads:   svc.jobReads,
		Authorizer: cfg.authorizer,
		States:     newOutputStates(svc),
		Namespaces: svc.namespaces,
		Audit:      entries,
		Logger:     cfg.logger,
		Now:        cfg.now,
	})
	if err != nil {
		return nil, fmt.Errorf("output checker: %w", err)
	}

	return checker, nil
}

// newOutputReader builds the reader of the root outputs of a unit, for the
// tool-neutral outputs route.
func newOutputReader(cfg *settings, svc services) (*outputsharesvc.Reader, error) {
	checker, err := newOutputChecker(cfg, svc)
	if err != nil {
		return nil, err
	}

	reader, err := outputsharesvc.NewReader(outputsharesvc.ReaderConfig{
		States:  newOutputStates(svc),
		Checker: checker,
		Sources: map[string]outputshare.Outputs{
			opentofuTool: workspace.NewOutputStates(svc.workspaces),
			pulumiTool:   stack.NewOutputStates(svc.stacks, svc.updates),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("output reader: %w", err)
	}

	return reader, nil
}

// newOutputSharingParts builds the service of the output sharing setting and
// the reader of outputs for the inventory API.
func newOutputSharingParts(cfg *settings, svc services) (*outputsharesvc.Service, *outputsharesvc.Reader, error) {
	sharing, err := newOutputSharingService(cfg)
	if err != nil {
		return nil, nil, err
	}

	outputs, err := newOutputReader(cfg, svc)
	if err != nil {
		return nil, nil, err
	}

	return sharing, outputs, nil
}

// errTriggerReadPorts reports a trigger store without the ports that check the
// current grants for a trigger job.
var errTriggerReadPorts = errors.New("a trigger store needs principal records and an authorizer to check output reads")

// newTriggerReadCheck returns the grant check of output reads by trigger jobs
// over the trigger store of cfg. A trigger store without principal records or
// an authorizer is an error: it would start jobs whose output reads always
// fail.
func newTriggerReadCheck(cfg *settings) (*trigger.OutputReadCheck, error) {
	records, ok := cfg.namespaceStore.(principal.RecordStore)
	if !ok || cfg.authorizer == nil {
		return nil, errTriggerReadPorts
	}
	resolver := triggersvc.SaverRecords{Records: records}
	check, err := trigger.NewOutputReadCheck(cfg.triggerStore, resolver, cfg.authorizer)
	if err != nil {
		return nil, fmt.Errorf("trigger output checks: %w", err)
	}
	return check, nil
}

// addJobReads gives all output adapters one denial budget per job. A custom
// store without the rule or job ports can serve personal reads only.
func (s *services) addJobReads(cfg *settings) error {
	provider, ok := cfg.namespaceStore.(OutputSharingSettingsStore)
	if !ok || cfg.jobStore == nil || cfg.inventoryReader == nil || s.collections == nil {
		return nil
	}
	rules, ok := provider.OutputSharingSettings().(outputshare.Store)
	if !ok {
		return nil
	}
	reads, err := outputsharesvc.NewJobReads(
		cfg.jobStore,
		cfg.inventoryReader,
		s.collections,
		rules,
		nil,
	)
	if err != nil {
		return fmt.Errorf("job output checks: %w", err)
	}
	// With no trigger store, no job has a trigger: the reads refuse every
	// trigger job.
	if cfg.triggerStore != nil {
		triggers, triggerErr := newTriggerReadCheck(cfg)
		if triggerErr != nil {
			return triggerErr
		}
		records, hasRecords := cfg.namespaceStore.(principal.RecordStore)
		if !hasRecords {
			return errTriggerReadPorts
		}
		reads = reads.WithTriggers(triggers, records)
	}
	s.jobReads = reads
	return nil
}
