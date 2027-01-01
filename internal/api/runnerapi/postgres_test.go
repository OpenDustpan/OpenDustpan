package runnerapi_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/pgtest"
	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/idempotency/idempotencytest"
)

// postgresEnv names the variable with the URL of a PostgreSQL server for the
// tests. Each test uses a schema of its own.
const postgresEnv = "DUSTPAN_TEST_POSTGRES_URL"

const schemaSuffixBytes = 6

func openPostgres(t *testing.T) stores {
	t.Helper()

	return openPostgresAt(t, newSchema(t))
}

// newSchema makes a schema for one test and returns the URL that uses it.
func newSchema(t *testing.T) string {
	t.Helper()

	base := os.Getenv(postgresEnv)

	suffix := make([]byte, schemaSuffixBytes)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatalf("random schema name: %v", err)
	}

	name := "test_" + hex.EncodeToString(suffix)

	if err := execSQL(t.Context(), base, "CREATE SCHEMA "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create schema: %v", err)
	}

	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse %s: %v", postgresEnv, err)
	}

	q := u.Query()
	q.Set("search_path", name)
	u.RawQuery = q.Encode()

	// The cleanup drops the tables one at a time, then the schema and the
	// control schema <name>_control of the store.
	pgtest.DropSchemaAtCleanup(t, base, name)

	return u.String()
}

// openPostgresAt opens a store on the schema at schemaURL. Two calls with
// one URL give two instances of one installation.
func openPostgresAt(t *testing.T, schemaURL string) stores {
	t.Helper()

	s, err := postgres.Open(t.Context(), schemaURL)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(s.Close)

	return stores{
		records:    s.Idempotency(idempotencytest.TestWrapper(t, 1)),
		namespaces: s, operations: s.DurableOperations(), jobs: s.Jobs(), jobtokens: s.JobTokens(), units: s,
		runners: s.Runners(), audit: s, ageCancel: ageCancelPostgres(schemaURL),
		expireClaim: func(c durable.Claim) { expireLease(t, "pgx", schemaURL, c) },
		classify:    func(id string) { classifyPrincipal(t, "pgx", schemaURL, id) },
	}
}

func execSQL(ctx context.Context, dbURL, statement string) error {
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	_, execErr := conn.Exec(ctx, statement)
	if execErr != nil {
		execErr = fmt.Errorf("%s: %w", statement, execErr)
	}

	if closeErr := conn.Close(ctx); closeErr != nil {
		return errors.Join(execErr, fmt.Errorf("close: %w", closeErr))
	}

	return execErr
}

// ageCancelPostgres returns the ageCancel of the PostgreSQL store at schemaURL.
func ageCancelPostgres(schemaURL string) func(context.Context, string, time.Duration) error {
	return func(ctx context.Context, operation string, age time.Duration) error {
		if !operationID.MatchString(operation) {
			return fmt.Errorf("%w: %q", errOperationID, operation)
		}

		conn, err := pgx.Connect(ctx, schemaURL)
		if err != nil {
			return fmt.Errorf("connect: %w", err)
		}

		const stmt = `UPDATE durable_operations
			SET cancel_requested_at_ms = FLOOR(EXTRACT(EPOCH FROM clock_timestamp()) * 1000)::bigint - $1
			WHERE id = $2`

		_, execErr := conn.Exec(ctx, stmt, age.Milliseconds(), operation)
		if closeErr := conn.Close(ctx); closeErr != nil {
			return errors.Join(execErr, fmt.Errorf("close: %w", closeErr))
		}

		if execErr != nil {
			return fmt.Errorf("age cancel: %w", execErr)
		}

		return nil
	}
}
