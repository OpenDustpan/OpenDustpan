package dustpan

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"

	"opendustpan.org/opendustpan/pkg/setting"
)

// warnFreshAuthLockedOff writes one WARN line at each start when the static
// layer locks the fresh authentication off, so that nobody forgets the lock
// after a recovery. The audit entry of the start names the value and its
// source. A setting that the start cannot read stops the start.
func (s *Server) warnFreshAuthLockedOff(ctx context.Context) error {
	if s.ipLock.settings == nil {
		return nil
	}

	item, err := s.ipLock.settings.Effective(ctx, setting.InstallationScope(), setting.SettingFreshAuthEnabled)
	if err != nil {
		return fmt.Errorf("read the fresh authentication setting at the start: %w", err)
	}

	// A value that does not parse still needs the fresh step, so it gets no line.
	on, err := strconv.ParseBool(item.Value)
	if item.Locked && err == nil && !on {
		s.logger.WarnContext(ctx, "fresh authentication: locked off; sensitive changes need no fresh sign-in. "+
			"After a recovery, remove this lock and start the server again", slog.String("locked_by", item.LockedBy))
	}

	return nil
}
