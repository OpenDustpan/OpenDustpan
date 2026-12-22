package postgres

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/backup"
)

// checkStagedProbeUsage checks each row of the staged probe ledger with the
// rules of a write. A row that fails makes the backup corrupt, so a restore
// never brings in a charge that the store would refuse. The error holds no
// value of the row. It returns backup.ErrCorrupt.
//
// Defense in depth: the column checks of the table refuse a wrong check name,
// attempt or count and a time that is not positive. This check does not rely on
// them. It also refuses a malformed probe ID, model label or request ID and a
// year above 9999, which they accept.
func checkStagedProbeUsage(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT probe_id, check_name, attempt, origin, model, provider_request_id, " +
		"input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, recorded_at_ms FROM " + stagingTable(staging, "agent_probe_usage")

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged probe usage: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			rec               agent.ProbeUsage
			id, check, origin string
			ms                int64
		)

		scanErr := rows.Scan(
			&id, &check, &rec.Attempt, &origin, &rec.Model, &rec.ProviderRequestID,
			&rec.Usage.InputTokens, &rec.Usage.OutputTokens,
			&rec.Usage.CacheReadTokens, &rec.Usage.CacheWriteTokens, &ms,
		)
		if scanErr != nil {
			return fmt.Errorf("read staged probe usage: %w", backup.ErrExportRead)
		}

		rec.Probe, rec.Check, rec.At = agent.ProbeRef(id), agent.CheckName(check), time.UnixMilli(ms)
		if origin != agent.ProbeUsageOrigin || rec.Validate() != nil {
			return fmt.Errorf("a staged probe usage row is not valid: %w", backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged probe usage: %w", backup.ErrExportRead)
	}

	return nil
}
