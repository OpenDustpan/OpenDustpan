package jobproxy_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
)

// goodRecord returns a record that passes each check.
func goodRecord() jobproxy.Record {
	return jobproxy.Record{
		ID: 1, Part: jobproxy.PartStart, Time: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		Operation: jobproxy.OperationPlan, Mode: jobproxy.ModeInspect, Method: "GET", Host: "api.example.com:443",
		Path: "/v1/items", Rule: "example", Reason: jobproxy.RecordReasonNone, Status: 200, Bytes: 12,
	}
}

func TestNewRecordBatchRefusesHostileFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, field string
		change      func(r *jobproxy.Record)
	}{
		{"zero id", "id", func(r *jobproxy.Record) { r.ID = 0 }},
		{"negative id", "id", func(r *jobproxy.Record) { r.ID = -1 }},
		{"unknown part", "part", func(r *jobproxy.Record) { r.Part = "middle" }},
		{"no part", "part", func(r *jobproxy.Record) { r.Part = "" }},
		{"no time", "time", func(r *jobproxy.Record) { r.Time = time.Time{} }},
		{"year 10000", "time", func(r *jobproxy.Record) { r.Time = r.Time.AddDate(8000, 0, 0) }},
		{"unknown operation", "operation", func(r *jobproxy.Record) { r.Operation = "read" }},
		{"unknown mode", "mode", func(r *jobproxy.Record) { r.Mode = "open" }},
		{"method with a line break", "method", func(r *jobproxy.Record) { r.Method = "GET\nX" }},
		{"long method", "method", func(r *jobproxy.Record) { r.Method = strings.Repeat("A", 33) }},
		{"host with a line break", "host", func(r *jobproxy.Record) { r.Host = "a.example.com\r\nx" }},
		{"host with user info", "host", func(r *jobproxy.Record) { r.Host = "user@example.com" }},
		{"host that is not ASCII", "host", func(r *jobproxy.Record) { r.Host = "ex\u0430mple.com" }},
		{"long host", "host", func(r *jobproxy.Record) { r.Host = strings.Repeat("a", 262) }},
		{"path with a query", "path", func(r *jobproxy.Record) { r.Path = "/v1?token=secret-value" }},
		{"path with dots", "path", func(r *jobproxy.Record) { r.Path = "/v1/../x" }},
		{"path with a control character", "path", func(r *jobproxy.Record) { r.Path = "/v1/\x1b[2J" }},
		{"rule with a space", "rule", func(r *jobproxy.Record) { r.Rule = "a b" }},
		{"long rule", "rule", func(r *jobproxy.Record) { r.Rule = strings.Repeat("a", 65) }},
		{"free text in the reason", "reason", func(r *jobproxy.Record) { r.Reason = "Authorization: secret-value" }},
		{"negative status", "status", func(r *jobproxy.Record) { r.Status = -1 }},
		{"status of four digits", "status", func(r *jobproxy.Record) { r.Status = 1000 }},
		{"negative bytes", "bytes", func(r *jobproxy.Record) { r.Bytes = -1 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bad := goodRecord()
			tt.change(&bad)

			_, err := jobproxy.NewRecordBatch([]jobproxy.Record{goodRecord(), bad})
			if !errors.Is(err, jobproxy.ErrRecord) || !strings.HasSuffix(err.Error(), "record 1: "+tt.field) {
				t.Fatalf("NewRecordBatch = %v; want ErrRecord for the field %s of record 1", err, tt.field)
			}

			if strings.Contains(err.Error(), "secret-value") {
				t.Fatalf("the error %q shows the value", err)
			}
		})
	}
}

func TestNewRecordBatchLimitsTheNumber(t *testing.T) {
	t.Parallel()

	for _, n := range []int{0, jobproxy.MaxBatchRecords + 1} {
		records := make([]jobproxy.Record, n)
		for i := range records {
			records[i] = goodRecord()
		}

		if _, err := jobproxy.NewRecordBatch(records); !errors.Is(err, jobproxy.ErrRecord) {
			t.Errorf("a batch of %d records = %v; want ErrRecord", n, err)
		}
	}
}

func TestRecordBatchKeepsItsOwnRecords(t *testing.T) {
	t.Parallel()

	records := []jobproxy.Record{goodRecord()}

	b, err := jobproxy.NewRecordBatch(records)
	if err != nil {
		t.Fatal(err)
	}

	records[0].Host = "changed\nafter"

	lines, err := b.Lines()
	if err != nil || bytes.Contains(lines, []byte("changed")) {
		t.Fatalf("Lines = %q, %v; want the record that was checked", lines, err)
	}
}

func TestRecordLinesRoundTrip(t *testing.T) {
	t.Parallel()

	end, refused := goodRecord(), goodRecord()
	end.Part = jobproxy.PartEnd
	refused.ID, refused.Part, refused.Mode, refused.Rule = 2, jobproxy.PartRefused, "", ""
	refused.Reason, refused.Status = jobproxy.RecordReasonNoRuleHost, 403

	want := []jobproxy.Record{goodRecord(), end, refused}

	b, err := jobproxy.NewRecordBatch(want)
	if err != nil {
		t.Fatal(err)
	}

	if n := b.Counts(); n != (jobproxy.RecordCounts{Allowed: 1, Refused: 1}) {
		t.Fatalf("Counts = %+v; want 1 allowed and 1 refused", n)
	}

	lines, err := b.Lines()
	if err != nil {
		t.Fatal(err)
	}

	got, err := jobproxy.ParseRecordLines(lines)
	if err != nil || len(got) != len(want) {
		t.Fatalf("ParseRecordLines = %+v, %v; want %d records", got, err, len(want))
	}

	for i := range want {
		if got[i] != want[i] {
			t.Errorf("record %d = %+v; want %+v", i, got[i], want[i])
		}
	}
}

func TestParseRecordLinesRefusesChangedLines(t *testing.T) {
	t.Parallel()

	b, err := jobproxy.NewRecordBatch([]jobproxy.Record{goodRecord()})
	if err != nil {
		t.Fatal(err)
	}

	lines, err := b.Lines()
	if err != nil {
		t.Fatal(err)
	}

	for name, changed := range map[string][]byte{
		"not JSON":        []byte("x\n"),
		"unknown field":   bytes.Replace(lines, []byte(`{"id"`), []byte(`{"header":"x","id"`), 1),
		"hostile host":    bytes.Replace(lines, []byte("api.example.com"), []byte(`a\nb`), 1),
		"query in a path": bytes.Replace(lines, []byte("/v1/items"), []byte("/v1?x=1"), 1),
	} {
		if got, parseErr := jobproxy.ParseRecordLines(changed); !errors.Is(parseErr, jobproxy.ErrRecord) {
			t.Errorf("%s: ParseRecordLines = %+v, %v; want ErrRecord", name, got, parseErr)
		}
	}
}

func TestCleanMakesAHostileRequestValid(t *testing.T) {
	t.Parallel()

	r := goodRecord()
	r.Method, r.Host, r.Path = "get x", "a\nb", "/a?b"

	c := r.Clean()
	if c.Method != "" || c.Host != "" || c.Path != "" || c.Rule != r.Rule || c.ID != r.ID {
		t.Fatalf("Clean = %+v; want an empty method, host and path and no other change", c)
	}

	if _, err := jobproxy.NewRecordBatch([]jobproxy.Record{c}); err != nil {
		t.Fatalf("NewRecordBatch of a clean record = %v", err)
	}

	if good := goodRecord(); good.Clean() != good {
		t.Fatalf("Clean changed a valid record: %+v", good.Clean())
	}
}
