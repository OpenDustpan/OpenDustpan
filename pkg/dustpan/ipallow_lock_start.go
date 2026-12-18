package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/setting"
)

// ipAllowlistLockPath is the value path of the audit entry of a lock of the
// IP allowlists to off.
const ipAllowlistLockPath = "/ip-allowlists/enabled"

// ipAllowlistLockSubject is the subject of that entry: the server writes it at
// the start, and no principal acts.
const ipAllowlistLockSubject = "server"

// errIPAllowlistLockNoAudit means that the static layer locks the IP
// allowlists off and the server has no audit store of the installation scope
// to record it.
var errIPAllowlistLockNoAudit = errors.New(
	"the IP allowlists are locked off and the server cannot record it in the audit log",
)

// errIPAllowlistLockout means that the static layer locks the IP allowlists
// on and the installation list is empty or does not decode. The start would
// deny every credentialed request.
var errIPAllowlistLockout = errors.New(
	"the option --ip-allowlists locks " + ipallow.SettingEnabled + " on and no usable installation list is stored: " +
		"start with --ip-allowlists=false, store a list with PATCH /api/dustpan/v1/settings " +
		"(" + ipallow.SettingInstallation + "), then start with --ip-allowlists=true",
)

// ipAllowlistLockStart is what the start needs to record a lock of the IP
// allowlists to off.
type ipAllowlistLockStart struct {
	// settings reads the effective value of the switch. It is nil when the
	// server keeps no settings: the switch is off and nothing locks it.
	settings *setting.Service
	// audit is the audit store of the installation scope, or nil.
	audit      audit.ServerStore
	namespaces namespace.Store
}

// newIPAllowlistLockStart returns the start record of the lock of the IP
// allowlists of cfg.
func newIPAllowlistLockStart(cfg *settings) ipAllowlistLockStart {
	server, ok := cfg.namespaceStore.(audit.ServerStore)
	if !ok {
		server = nil
	}

	return ipAllowlistLockStart{
		settings:   newSettingService(cfg, cfg.namespaceStore),
		audit:      server,
		namespaces: cfg.namespaceStore,
	}
}

// recordIPAllowlistLock writes one WARN line and one audit entry in the
// installation scope at each start when the static layer locks the switch of
// the IP allowlists to off, so that an administrator can see why the setting
// does not turn the lists on. A lock to on with a usable installation list
// can change the last lock record of a namespace. A lock to on with no usable list stops the
// start. A lock to off with no audit store, or an append that fails, stops the
// start: the lists are never locked off with no record.
func (s *Server) recordIPAllowlistLock(ctx context.Context) error {
	if s.ipLock.settings == nil {
		return nil
	}

	item, err := s.ipLock.settings.Effective(ctx, setting.InstallationScope(), ipallow.SettingEnabled)
	if err != nil {
		return fmt.Errorf("read the IP allowlist switch at the start: %w", err)
	}

	if !item.Locked {
		// Keep the first unlocked state. Otherwise a later lock would look
		// like the first start and leave the old namespace ETag valid.
		return s.ipLock.settings.SyncInherited(ctx, item)
	}

	on := item.Value == "true"
	if on {
		if lockErr := s.refuseIPAllowlistLockout(ctx, item); lockErr != nil {
			return lockErr
		}
	} else if auditErr := s.recordIPAllowlistOff(ctx, item); auditErr != nil {
		return auditErr
	}

	if recordErr := s.ipLock.recordNamespaces(ctx, on); recordErr != nil {
		return recordErr
	}
	return s.ipLock.settings.SyncInherited(ctx, item)
}

func (s *Server) recordIPAllowlistOff(ctx context.Context, item setting.Item) error {
	s.logger.WarnContext(ctx, "IP allowlists: locked off", slog.String("locked_by", item.LockedBy))

	// Defense in depth: the options may leave the server with no audit store of
	// the installation scope. This check stays so that a server built another
	// way still does not run with the lists locked off and no record.
	if s.ipLock.audit == nil {
		return errIPAllowlistLockNoAudit
	}

	if _, err := s.ipLock.audit.AppendServer(ctx, ipAllowlistLockEntry(item, s.now())); err != nil {
		return fmt.Errorf("record the IP allowlists locked off: %w", err)
	}

	return nil
}

func (l ipAllowlistLockStart) recordNamespaces(ctx context.Context, on bool) error {
	namespaces, err := l.namespaces.ListNamespaces(ctx)
	if err != nil {
		return fmt.Errorf("list namespaces for the IP allowlist lock: %w", err)
	}
	store, ok := l.namespaces.(audit.ConditionalAppender)
	if !ok {
		store = nil
	}
	for i := range namespaces {
		if err := ipallow.RecordLock(ctx, store, namespaces[i].Fence(), on); err != nil {
			return err
		}
	}
	return nil
}

// refuseIPAllowlistLockout refuses the start when the static layer locks the
// IP allowlists on and the effective installation list is empty or does not
// decode: the runtime gate would deny every credentialed request, with no way
// to set the list through the API. The refusal is recorded as far as the
// server can, and it never depends on the record: a missing audit store or a
// failed append does not turn it into a start.
func (s *Server) refuseIPAllowlistLockout(ctx context.Context, lock setting.Item) error {
	list, err := s.ipLock.settings.Effective(ctx, setting.InstallationScope(), ipallow.SettingInstallation)
	if err != nil {
		return fmt.Errorf("read the IP allowlist installation list at the start: %w", err)
	}

	// The check of the PATCH and the gate at run time use the same rule: a list
	// that does not decode, or decodes to no entry, is not usable.
	if decoded, decodeErr := ipallow.DecodeList(list.Value); decodeErr == nil && !decoded.IsEmpty() {
		return nil
	}

	s.logger.WarnContext(ctx, "IP allowlists: locked on with no usable installation list",
		slog.String("locked_by", lock.LockedBy))

	if s.ipLock.audit != nil {
		entry := ipAllowlistLockoutEntry(lock, s.now())
		if _, appendErr := s.ipLock.audit.AppendServer(ctx, entry); appendErr != nil {
			s.logger.WarnContext(ctx, "record the refused start", slog.String("error", appendErr.Error()))
		}
	}

	return errIPAllowlistLockout
}

// ipAllowlistLockoutEntry returns the audit entry of a start that the server
// refused because the lock is on and the installation list is not usable.
func ipAllowlistLockoutEntry(lock setting.Item, at time.Time) audit.Entry {
	entry := ipAllowlistLockEntry(lock, at)
	entry.Outcome = audit.OutcomeDenied
	entry.Reason = "the start was refused: the static layer locks the IP allowlists on (" + lock.LockedBy +
		") and " + ipallow.SettingInstallation + " is empty or does not decode"

	return entry
}

// ipAllowlistLockEntry returns the audit entry of a lock of the IP allowlists
// to off.
func ipAllowlistLockEntry(item setting.Item, at time.Time) audit.Entry {
	return audit.Entry{
		At:         at.UTC(),
		Namespace:  audit.ServerScope,
		Subject:    ipAllowlistLockSubject,
		IDPSubject: "",
		TokenID:    "",
		Action:     string(identity.ActionServerManageSettings),
		Object:     audit.ServerScope.String(),
		ObjectID:   "",
		Version:    "",
		ValuePath:  ipAllowlistLockPath,
		ValueCount: nil,
		Changes: []audit.Change{
			{Key: ipallow.SettingEnabled, Old: nil, New: item.Value, Layer: string(item.Source), TakesEffect: ""},
		},
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelStartup,
		Kind:          audit.KindSecurity,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		Reason:        "the static layer locks the IP allowlists off: " + item.LockedBy,
		PrincipalKind: "",
		JobID:         "",
		Origin:        nil,
	}
}
