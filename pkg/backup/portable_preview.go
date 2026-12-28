package backup

import (
	"time"

	pe "opendustpan.org/opendustpan/internal/previewexemption"
)

// Check the complete record before staging, including any retained revocation.
func validPreviewRow(table PortableTable, values []any) bool {
	fields := map[string]string{}
	times := map[string]int64{}
	for i, col := range table.Columns {
		switch v := values[i].(type) {
		case string:
			fields[col.Name] = v
		case int64:
			times[col.Name] = v
		default:
			return false
		}
	}
	row := pe.Row{
		ID:          fields["id"],
		NamespaceID: fields["namespace_id"],
		UnitID:      fields["unit_id"],
		RuleID:      fields["rule_id"],
		Revision:    fields["revision"],
		ClassID:     fields["class_id"],
		PrincipalID: fields["principal_id"],
		CreatorID:   fields["creator_id"],
		Reason:      fields["reason"],
		CreatedAtMs: times["created_at_ms"],
		Expiry:      fields["expiry"],
		EndMs:       times["end_ms"],
		RevokedAtMs: 0,
	}
	revoked := times["revoked_at_ms"]
	if revoked != 0 && (revoked < row.CreatedAtMs || !pe.Instant(time.UnixMilli(revoked))) {
		return false
	}
	_, err := pe.Decode(
		row,
		pe.Scope{
			NamespaceID: row.NamespaceID,
			UnitID:      row.UnitID,
			RuleID:      row.RuleID,
			Revision:    row.Revision,
			ClassID:     row.ClassID,
		},
	)
	return err == nil
}

func invalidPreviewRow(table PortableTable, values []any) bool {
	return table.Table == TablePreviewExemptions && !validPreviewRow(table, values)
}
