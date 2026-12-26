package jobstore

import (
	"context"
	"errors"
	"log/slog"
)

// LogUnitRead logs cause, the error of a failed read of the unit unitID, one
// time. The level is error. A request that its caller canceled is no failure of
// the store, so its level is info.
func LogUnitRead(ctx context.Context, logger *slog.Logger, unitID string, cause error) {
	level := slog.LevelError
	if errors.Is(ctx.Err(), context.Canceled) {
		level = slog.LevelInfo
	}

	logger.LogAttrs(ctx, level, "read the namespace of the unit of a job",
		slog.String("unit_id", unitID), slog.String("error", cause.Error()))
}
