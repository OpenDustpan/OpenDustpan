package dustpan

import (
	"context"
	"fmt"
	"time"

	serverapi "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/setting"
)

// enrollmentCodeStore is a store that keeps the enrollment codes and the count
// of the wrong ones. Both SQL adapters are one.
type enrollmentCodeStore interface {
	mfa.EnrollmentCodeStore
	mfasvc.FactorLocks
}

// wireEnrollmentCodes gives the console sign-in the service of the enrollment
// codes. A server with no settings, or whose store keeps no codes, gets no
// service, and the handler then mounts no route of the codes.
func wireEnrollmentCodes(
	cfg *settings, signIn *serverapi.SignIn, settingsSvc *setting.Service, checks passkeyAccess,
) error {
	store, ok := cfg.namespaceStore.(enrollmentCodeStore)
	if !ok || settingsSvc == nil {
		cfg.logger.Info("enrollment codes are off: the server keeps no settings or no codes")

		return nil
	}

	codes, err := mfasvc.NewEnrollmentCodes(mfasvc.EnrollmentCodesConfig{
		Store: store, Audit: checks.entries, Locks: store, Now: cfg.now, Log: cfg.logger,
		Authorizer: checks.authz, Reach: checks.reach, FreshWindow: checks.window,
		Life: func(ctx context.Context) (time.Duration, error) {
			item, readErr := settingsSvc.Effective(ctx, setting.InstallationScope(), mfa.SettingEnrollmentCodeLife)
			if readErr != nil {
				return 0, fmt.Errorf("read the setting %s: %w", mfa.SettingEnrollmentCodeLife, readErr)
			}

			return mfa.ParseEnrollmentCodeLife(item.Value)
		},
	})
	if err != nil {
		return fmt.Errorf("enrollment codes: %w", err)
	}

	signIn.EnrollmentCodes = codes

	return nil
}
