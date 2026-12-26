package storetest

import (
	"slices"
	"strconv"
	"testing"
)

const insertDelivery = `INSERT INTO follows_deliveries (
namespace_id, trigger_id, source_unit_id, version_id, target_unit_id, run_as_id,
outcome, reason, limit_name, limit_value, job_id, started_by, newer_version_id,
published_at_ms, ended_at_ms, attempt_count, next_attempt_ms, claim_id, outage_since_ms, notified_at_ms
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)`

const matchDelivery = `SELECT count(*) FROM follows_deliveries WHERE
namespace_id=$1 AND trigger_id=$2 AND source_unit_id=$3 AND version_id=$4 AND target_unit_id=$5 AND run_as_id=$6
AND outcome=$7 AND reason=$8 AND limit_name=$9 AND limit_value=$10 AND job_id=$11 AND started_by=$12
AND newer_version_id=$13 AND published_at_ms=$14 AND ended_at_ms=$15 AND attempt_count=$16
AND next_attempt_ms=$17 AND claim_id=$18 AND outage_since_ms=$19 AND notified_at_ms=$20`

const (
	deliveryPending    = "pending"
	deliveryStarted    = "started"
	deliverySuperseded = "superseded"
)

func deliveryRows() [][]any {
	const (
		source    = "source-a"
		target    = "target-a"
		actor     = "actor-a"
		triggerID = "trigger"
	)
	// The first four rows vary one key column at a time. The last two
	// keep empty and malformed trigger values verbatim.
	return [][]any{
		{
			"a", triggerID, source, "v", target, actor,
			deliveryPending, "", "", 0, "", "", "", 101, 0, 1, 102, "claim-a", 103, 104,
		},
		{
			"b", triggerID, "source-b", "v", "target-b", "actor-b",
			deliveryStarted, "", "", 0, "job-b", "worker", "", 201, 202, 2, 0, "", 0, 0,
		},
		{
			"a", "other", source, "v", "target-c", "",
			"refused", "job.limit", "unit", 3, "", "", "", 101, 105, 3, 0, "", 0, 0,
		},
		{
			"a", triggerID, source, "v2", target, actor,
			deliverySuperseded, "", "", 0, "", "", "v3", 106, 107, 0, 0, "", 0, 0,
		},
		{
			"a", "t4", source, "v", "target-d", "",
			"canceled", "", "", 0, "", "", "", 101, 108, 0, 0, "", 0, 0,
		},
		{
			"a", "t5", source, "v", "target-e", "",
			"expired", "", "", 0, "", "", "", 101, 109, 0, 0, "", 0, 0,
		},
		{
			"a", "", source, "v", "", "",
			deliveryPending, "", "", 0, "", "", "", 101, 0, 0, 101, "", 0, 0,
		},
		{
			"a", " bad/trigger ", source, "v", " bad/target ", " bad/actor ",
			deliveryPending, "", "", 0, "", "", "", 101, 0, 0, 101, "", 0, 0,
		},
	}
}

// CheckFollowsDeliverySchema exercises the migrated table without a publisher.
// insert returns the database error code or the empty string on success.
func CheckFollowsDeliverySchema(t *testing.T, insert func(string, ...any) string,
	count func(string, ...any) int, duplicate, check string,
) {
	t.Helper()

	rows := deliveryRows()

	for i, row := range rows {
		if code := insert(insertDelivery, row...); code != "" {
			t.Fatalf("insert row %d: unexpected code %s", i, code)
		}
	}

	conflict := slices.Clone(rows[0])
	conflict[5] = "replacement"
	if code := insert(insertDelivery, conflict...); code != duplicate {
		t.Errorf("duplicate: got %q, want %q", code, duplicate)
	}

	const (
		jobID       = "job"
		nextID      = "next"
		publishedAt = 101
	)
	for i, tc := range []struct{ outcome, job, newer string }{
		{"unknown", "", ""},
		{deliveryStarted, "", ""},
		{deliverySuperseded, "", ""},
		{deliveryPending, jobID, ""},
		{deliveryPending, "", nextID},
		{deliveryStarted, jobID, nextID},
		{deliverySuperseded, jobID, nextID},
	} {
		code := insert(insertDelivery, "a", strconv.Itoa(i), "source-a", "v", "target", "",
			tc.outcome, "", "", 0, tc.job, "", tc.newer, publishedAt, 0, 0, 0, "", 0, 0)
		if code != check {
			t.Errorf("invalid combination %+v: got %q, want %q", tc, code, check)
		}
	}

	if n := count("SELECT count(*) FROM follows_deliveries"); n != len(rows) {
		t.Errorf("got %d rows, want %d", n, len(rows))
	}
	for i, row := range rows {
		if n := count(matchDelivery, row...); n != 1 {
			t.Errorf("row %d: got %d exact matches, want one", i, n)
		}
	}
}
