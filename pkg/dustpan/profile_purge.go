package dustpan

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profilePurgePurpose is the name of the housekeeping purpose of the purge of
// deleted profiles.
const profilePurgePurpose = "profile-purge"

// profilePurger runs the purge of the deleted profiles whose recovery window
// ended, as the housekeeping principal of the purpose profile-purge.
type profilePurger struct {
	profiles *profile.Service
	actor    profile.Actor
	logger   *slog.Logger
}

// noProfilePurger returns the purge that runs nothing: the server keeps no
// profiles.
func noProfilePurger() profilePurger {
	var none profilePurger

	return none
}

// newProfilePurger returns the purge of the server, or the zero value, which
// runs nothing, when the server keeps no profiles. It answers ErrMissingOption
// when the purpose of the purge is not in the closed list: no purge runs
// without its principal. onFailure counts the audit entry of a denied purge that
// was not written.
func newProfilePurger(svc services, cfg *settings, onFailure func()) (profilePurger, error) {
	none := noProfilePurger()

	if cfg.profiles.store == nil || cfg.profiles.sessions == nil {
		return none, nil
	}

	housekeeper, err := housekeepingPrincipalOf(profilePurgePurpose)
	if err != nil {
		return none, err
	}

	// The outbox is nil when the store of the sinks keeps none: the service
	// then sends no notice and logs each one.
	var outbox notify.Outbox
	if ob, ok := cfg.sinks.store.(notify.Outbox); ok {
		outbox = ob
	}

	profiles, err := newProfileService(profileInputs{
		profiles: nil, store: cfg.profiles.store, openSessions: cfg.profiles.sessions,
		attachments: cfg.profiles.attachments, entries: cfg.namespaceStore,
		namespaces: svc.namespaces, sealer: svc.secrets, authenticator: cfg.authenticator,
		authorizer: cfg.authorizer, sessions: nil, policies: nil, idempotency: nil, denialLimiter: nil,
		onFailure: onFailure, logger: cfg.logger, now: cfg.now, retention: cfg.softDeleteRetention,
		addressGate: nil, notifier: outbox, fresh: freshPolicyOf(cfg),
		// The purge saves no profile.
		units: nil, deletedUnits: nil,
	})
	if err != nil {
		return none, fmt.Errorf("profile purge: %w", err)
	}

	return profilePurger{
		profiles: profiles, actor: profile.Actor{Principal: housekeeper, By: profilePurgeEntry()}, logger: cfg.logger,
	}, nil
}

// profilePurgeEntry is the template of the audit entry of each purge. The
// profile service fills the subject, the action, the object and the time.
func profilePurgeEntry() audit.Entry {
	return audit.Entry{
		At: time.Time{}, Namespace: "", Subject: "", IDPSubject: "", TokenID: "", Action: "", Object: "",
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, RequestID: "",
		ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: audit.PrincipalKindService, JobID: "", Origin: nil,
	}
}

// profilePurgeSchedule returns the schedule of the purge, or none when the
// server has no purge.
func (s *Server) profilePurgeSchedule() []durable.ScheduleSpec {
	if s.profilePurger.profiles == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: profile.RetentionExpiryName, Kind: profile.KindRetentionExpiry, Version: profile.RetentionExpiryVersion,
		Interval: profile.RetentionExpiryInterval, Input: nil,
	}}
}

// profilePurgeKind returns the runner kind of the schedule of the purge. Its
// step returns the error of a run, so the runner counts a failed run as a
// failed attempt. The output of the step is the result of the run in JSON.
// The step writes one log line with the counts.
func (s *Server) profilePurgeKind() []durable.KindSpec {
	if s.profilePurger.profiles == nil {
		return nil
	}

	return []durable.KindSpec{{
		Kind:       profile.KindRetentionExpiry,
		Version:    profile.RetentionExpiryVersion,
		MinVersion: profile.RetentionExpiryVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				return s.profilePurger.run(ctx)
			}},
		},
		EndStuck: nil,
	}}
}

// profilePurgeResult is what one run of the purge did. The durable step of
// the schedule stores it, in JSON, as its output. The audit log holds an
// entry for each purge and for each denied purge.
type profilePurgeResult struct {
	// Purged holds the ID of each profile that the run purged.
	Purged []string `json:"purged"`
}

func profileIDs(ds []profile.Deleted) []string {
	out := make([]string, 0, len(ds))
	for i := range ds {
		out = append(out, string(ds[i].ID))
	}

	return out
}

// run runs one pass of the purge and answers its result in JSON.
func (p *profilePurger) run(ctx context.Context) ([]byte, error) {
	actor := p.actor

	purged, err := p.profiles.Purge(ctx, &actor)
	res := profilePurgeResult{Purged: profileIDs(purged)}

	attrs := []slog.Attr{
		slog.Int("purged", len(res.Purged)),
		slog.String("principal", actor.Principal.Subject), slog.String("action", string(identity.ActionProfilePurge)),
	}

	if err != nil {
		p.logger.LogAttrs(ctx, slog.LevelWarn, "profile purge: stopped with an error",
			append(attrs, slog.String("error", err.Error()))...)

		return nil, fmt.Errorf("profile purge: %w", err)
	}

	p.logger.LogAttrs(ctx, slog.LevelInfo, "profile purge: purged the profiles whose retention period ended",
		attrs...)

	out, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("profile purge: encode the result: %w", err)
	}

	return out, nil
}
