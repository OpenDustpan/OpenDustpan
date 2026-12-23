package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/authgate"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/gowebauthn"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// passkeyWiring holds the service of the passkeys. The service is nil when
// the store keeps no passkeys, when the server has no public URL, or when the
// public URL cannot give a relying party. The passkey routes are then not
// mounted.
type passkeyWiring struct {
	service *mfasvc.Service
}

// passkeyAccess holds the audit sink of the passkey service and the checks
// that it makes for the rotation of a break-glass passkey: the action on the
// installation and the reach of the caller against the reach of the person.
// A nil reach refuses every rotation.
type passkeyAccess struct {
	entries mfasvc.Auditor
	authz   identity.Authorizer
	reach   *access.ReachConfig
	// window returns the token freshness window of the session policy. Nil
	// means that no sign-in is fresh.
	window func(ctx context.Context) time.Duration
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

// newPasskeyService builds the service of the passkeys on the namespace
// store when that store also holds passkeys. The relying party ID and the
// origin come from publicURL, the external URL of the server. The entries of
// the changes and of the refusals go to entries, in the scope of the
// installation.
//
// A public URL that cannot give a relying party is not a start-up error: the
// server runs as before, with no passkey route, and the log line names the
// reason. A browser runs a passkey ceremony only in a secure context, so the
// URL is https, or http on localhost.
func newPasskeyService(
	store namespace.Store, publicURL string, now func() time.Time, log *slog.Logger, checks passkeyAccess,
) (passkeyWiring, error) {
	none := passkeyWiring{service: nil}

	passkeys, ok := store.(mfa.PasskeyStore)
	if !ok {
		log.Info("passkeys are off: the store keeps no passkeys")

		return none, nil
	}

	// The replay records of the sign-in with a passkey. Without them a response
	// could give two sessions, so the passkeys stay off.
	used, ok := store.(session.TicketStore)
	if !ok {
		log.Info("passkeys are off: the store keeps no used responses")

		return none, nil
	}

	// The person of a passkey says whether its sign-in has the lane of the
	// break-glass accounts.
	principals, ok := store.(mfasvc.PrincipalRecords)
	if !ok {
		log.Info("passkeys are off: the store keeps no principals")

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

	svc, err := mfasvc.New(mfasvc.Config{
		Store: passkeys, Used: used, Principals: principals, RP: rp, Audit: checks.entries, Now: now, Log: log,
		Lanes:      nil,
		Authorizer: checks.authz, Reach: checks.reach, FreshWindow: checks.window,
	})
	if err != nil {
		return none, fmt.Errorf("passkeys: %w", err)
	}

	watchBreakGlass(svc, store, log)

	return passkeyWiring{service: svc}, nil
}
