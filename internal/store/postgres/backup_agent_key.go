package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/agent"
	"opendustpan.org/opendustpan/pkg/backup"
)

// checkStagedAgentKey refuses a staged agent HMAC key with a wrong form: more
// than one row, another name, a length that a sealed key does not have, or no
// installation key beside it. A restore of such a row would stop the next
// start. The check does not open the key, so a damaged key of the right length
// passes, and the start reports it. The error holds no value of the row. It returns backup.ErrCorrupt.
//
// Defense in depth: the column checks of the table refuse another name and an
// empty value, and the read of the key refuses them too. This check does not
// rely on them.
func checkStagedAgentKey(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT COUNT(*), COUNT(*) FILTER (WHERE ref <> $1 OR length(ciphertext) <> $2 OR NOT EXISTS (" +
		"SELECT 1 FROM " + stagingTable(staging, "installation_secret_keys") + " WHERE scope_id = $1)) FROM " +
		stagingTable(staging, "agent_hmac_key")

	var rows, bad int64

	err := statementOf(query).queryRow(ctx, pool, agent.HMACKeyID, agent.SealedHMACKeySize).Scan(&rows, &bad)
	if err != nil {
		return fmt.Errorf("read the staged agent HMAC key: %w", backup.ErrExportRead)
	}

	if rows > 1 || bad != 0 {
		return fmt.Errorf("the staged agent HMAC key is not valid: %w", backup.ErrCorrupt)
	}

	return nil
}
