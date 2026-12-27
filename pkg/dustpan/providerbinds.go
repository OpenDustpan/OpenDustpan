package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/session"
)

// providerBindEvery is the period of the bind of a sign-in provider that
// maintenance mode refused at the start.
const providerBindEvery = 10 * time.Second

// errProviderOff is the error of a sign-in through a provider of the
// configuration whose issuer this server did not record or compare.
var errProviderOff = errors.New("the server did not record the issuer of the sign-in provider")

// providerBinds is the switch of the providers of the configuration: a
// provider is on after this process recorded its issuer, or found the same
// issuer in the store. It starts with each provider off, so a provider that
// nothing bound signs no person in.
type providerBinds struct {
	state map[string]serverapi.ProviderOffReason
	mu    sync.Mutex
}

func newProviderBinds() *providerBinds {
	return &providerBinds{state: map[string]serverapi.ProviderOffReason{}, mu: sync.Mutex{}}
}

// OffReason implements serverapi.ProviderSwitch.
func (b *providerBinds) OffReason(id string) serverapi.ProviderOffReason {
	b.mu.Lock()
	defer b.mu.Unlock()

	reason, ok := b.state[id]
	if !ok {
		return serverapi.ProviderOffNotRecorded
	}

	return reason
}

// set records the reason that keeps the provider id off, or that it is on.
func (b *providerBinds) set(id string, reason serverapi.ProviderOffReason) {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.state[id] = reason
}

// enabled returns the switch of the provider id, which its sign-in method
// reads at each sign-in. A provider that is off gives an error, so the method
// refuses the sign-in as not available, and never as a wrong password.
func (b *providerBinds) enabled(id string) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		if reason := b.OffReason(id); reason != serverapi.ProviderOn {
			return false, fmt.Errorf("%w: %s", errProviderOff, reason)
		}

		return true, nil
	}
}

// bindSignInProviders binds each provider of the console sign-in to its
// issuer, and refuses the start when the issuer of a provider ID changed:
// the subject of a person holds the provider ID, not the issuer. Only the api
// component serves the console sign-in, so a process without it binds
// nothing and never stops at a bound issuer that changed.
//
// Maintenance mode refuses the record of a provider that the store does not
// hold. The provider then stays off, and bindWaitingProviders records it after
// the mode.
func (s *Server) bindSignInProviders(ctx context.Context) error {
	if s.signInProviders.store == nil || !s.components.Has(ComponentAPI) {
		return nil
	}

	b := s.signInProviders

	for i := range b.providers {
		p := &b.providers[i]

		// The refusal of a changed issuer is one sentence, so it goes to the
		// operator as it is.
		err := session.BindProviders(ctx, b.store, []session.Provider{*p}, s.now().UTC())

		switch {
		case errors.Is(err, maintenance.ErrInMaintenance):
			b.binds.set(p.ID, serverapi.ProviderOffNotRecorded)
			s.logger.WarnContext(ctx, "the installation is in maintenance mode, so the server cannot record the "+
				"issuer of the sign-in provider: the provider is off, and the server records it after maintenance mode ends",
				slog.String("provider", p.ID))
		case err != nil:
			return err
		default:
			b.binds.set(p.ID, serverapi.ProviderOn)
		}
	}

	return nil
}

// waiting returns the providers that wait for the end of maintenance mode.
func (b providerBinding) waiting() []session.Provider {
	return slices.DeleteFunc(slices.Clone(b.providers), func(p session.Provider) bool {
		return b.binds.OffReason(p.ID) != serverapi.ProviderOffNotRecorded
	})
}

// bindWaitingProviders binds the providers that maintenance mode kept off at
// the start, each providerBindEvery, until none waits or ctx is done.
func (s *Server) bindWaitingProviders(ctx context.Context) {
	tick := time.NewTicker(providerBindEvery)
	defer tick.Stop()

	for len(s.signInProviders.waiting()) > 0 {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.bindWaitingProvidersOnce(ctx)
		}
	}
}

// bindWaitingProvidersOnce tries to bind each provider that waits. Another
// instance can record another issuer first: the provider then stays off, and
// the next start stops with the same error.
func (s *Server) bindWaitingProvidersOnce(ctx context.Context) {
	b := s.signInProviders

	waiting := b.waiting()
	for i := range waiting {
		p := &waiting[i]
		err := session.BindProviders(ctx, b.store, []session.Provider{*p}, s.now().UTC())

		switch {
		case err == nil:
			b.binds.set(p.ID, serverapi.ProviderOn)
			s.logger.InfoContext(ctx, "the server recorded the issuer of the sign-in provider: the provider is on",
				slog.String("provider", p.ID))
		case errors.Is(err, session.ErrIssuerChanged):
			b.binds.set(p.ID, serverapi.ProviderOffChanged)
			s.logger.ErrorContext(ctx, "the sign-in provider stays off: another issuer is recorded for its ID",
				slog.String("provider", p.ID), slog.String("error", err.Error()))
		case errors.Is(err, maintenance.ErrInMaintenance), ctx.Err() != nil:
			// The provider waits for the next try.
		default:
			s.logger.WarnContext(ctx, "the server cannot record the issuer of the sign-in provider: it tries again",
				slog.String("provider", p.ID), slog.String("error", err.Error()))
		}
	}
}
