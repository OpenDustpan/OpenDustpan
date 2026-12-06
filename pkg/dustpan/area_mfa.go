package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// passkeyWiring holds the service of the passkeys. The service is nil when
// the store keeps no passkeys, when the server has no public URL, or when the
// public URL cannot give a relying party. The passkey routes are then not
// mounted.
type passkeyWiring struct {
	service *mfasvc.Service
}

// watchBreakGlass makes svc alert the administrators after failed assertions
// for the passkeys of a break-glass account. The namespace store keeps both
// the principal records and the counts. A store that keeps either one gets
// no alert, and the log line says so.
func watchBreakGlass(svc *mfasvc.Service, store namespace.Store, log *slog.Logger) {
	principals, hasPrincipals := store.(mfasvc.PrincipalReader)

	counter, hasCounter := store.(authgate.NameLockCounter)
	if !hasPrincipals || !hasCounter {
		log.Warn("failed passkey assertions for break-glass accounts raise no alert: the store keeps no counts")

		return
	}

	svc.WatchBreakGlass(principals, counter)
}

// factorFreshCheck returns the fresh check of a factor change: the context
// carries a console session whose sign-in is inside the token freshness
// window of the session policy. It does not ask the setting freshAuthEnabled,
// so the setting never turns off the step of a factor change.
func factorFreshCheck(cfg *settings) (mfasvc.FreshCheck, error) {
	policies, err := newSessionPolicyService(cfg)
	if err != nil {
		return nil, fmt.Errorf("passkey freshness: %w", err)
	}

	check := tokenFreshCheck(policies, cfg.now, cfg.logger)

	return func(ctx context.Context) error { return check(ctx, "") }, nil
}

// newPasskeyService builds the service of the passkeys on the namespace
// store when that store also holds passkeys. The relying party ID and the
// origin come from publicURL, the external URL of the server. base gives the
// audit log of the changes and of the refusals (in the scope of the
// installation), the fresh check of a factor change and the clock; the
// function sets its store, its relying party and log.
//
// A public URL that cannot give a relying party is not a start-up error: the
// server runs as before, with no passkey route, and the log line names the
// reason. A browser runs a passkey ceremony only in a secure context, so the
// URL is https, or http on localhost.
func newPasskeyService(
	store namespace.Store, publicURL string, base mfasvc.Config, log *slog.Logger,
) (passkeyWiring, error) {
	none := passkeyWiring{service: nil}

	passkeys, ok := store.(mfa.PasskeyStore)
	if !ok {
		log.Info("passkeys are off: the store keeps no passkeys")

		return none, nil
	}

	external := strings.TrimSpace(publicURL)
	if external == "" {
		log.Info("passkeys are off: the server has no public URL")

		return none, nil
	}

	rp, err := gowebauthn.New(external)
	if err != nil {
		log.Warn("passkeys are off: the public URL gives no relying party", slog.String("reason", err.Error()))

		return none, nil
	}

	base.Store, base.RP, base.Log = passkeys, rp, log

	svc, err := mfasvc.New(base)
	if err != nil {
		return none, fmt.Errorf("passkeys: %w", err)
	}

	watchBreakGlass(svc, store, log)

	return passkeyWiring{service: svc}, nil
}
