package postgres

import (
	"context"
	"errors"
	"log/slog"
	"runtime"
	"strings"

	"opendustpan.org/opendustpan/internal/store/storeerr"
)

// storePackages starts the name of each function of the store packages.
const storePackages = "opendustpan.org/opendustpan/internal/store/"

// maxStoreFrames bounds the frames that storeOperation reads.
const maxStoreFrames = 64

// logHoldLimit logs a write that PostgreSQL ended at the time limit of its transaction:
// auditlock.HoldLimit, or a smaller value of the database or its role. The entry names
// the operation of the store, so an operator can find the slow write. It holds no value
// of the write.
func (s *Store) logHoldLimit(ctx context.Context, err error) {
	var failed *storeerr.Error
	if !errors.As(err, &failed) || failed.Class() != storeerr.TransactionTimeout {
		return
	}

	s.logger.WarnContext(ctx, "write reached its time limit and was rolled back",
		slog.String("operation", storeOperation()))
}

// storeOperation returns the name of the function of the store that the caller of the
// store called, for example "postgres.(*Store).CreateUpdate".
func storeOperation() string {
	pcs := make([]uintptr, maxStoreFrames)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	name := ""

	for {
		frame, more := frames.Next()

		// The frames of pgx are between the frames of a function that runs in a
		// transaction and the function that began it, so the last match is the one
		// that the caller called.
		if operation, ok := strings.CutPrefix(frame.Function, storePackages); ok {
			name = operation
		}

		if !more {
			return name
		}
	}
}
