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
		Path: "/v1/items", Rule: "example", Reason: jobproxy.RecordReasonNone, Status: 0, Bytes: 0,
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
		{"a time that is year 0 in UTC", "time", func(r *jobproxy.Record) {
			r.Time = time.Date(1, 1, 1, 0, 30, 0, 0, time.FixedZone("", 3600))
		}},
		{"a time that is year 10000 in UTC", "time", func(r *jobproxy.Record) {
			r.Time = time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("", -3600))
		}},
		{"a start with a reason", "reason", func(r *jobproxy.Record) { r.Reason = jobproxy.RecordReasonTimeout }},
		{"a start with a status", "status", func(r *jobproxy.Record) { r.Status = 200 }},
		{"a start with bytes", "bytes", func(r *jobproxy.Record) { r.Bytes = 1 }},
		{"a refusal with no reason", "reason", func(r *jobproxy.Record) { r.Part = jobproxy.PartRefused }},
		{"another operation", "operation", func(r *jobproxy.Record) { r.Operation = jobproxy.OperationApply }},
		{"negative bytes", "bytes", func(r *jobproxy.Record) { r.Bytes = -1 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bad := goodRecord()
			bad.ID = 2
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
			records[i].ID = int64(i) + 1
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

	if lines := b.Lines(); bytes.Contains(lines, []byte("changed")) {
		t.Fatalf("Lines = %q; want the record that was checked", lines)
	}

	b.Lines()[0] = 'x'

	if lines := b.Lines(); lines[0] != '{' {
		t.Fatalf("Lines = %q after a change of its earlier result", lines)
	}
}

func TestRecordLinesRoundTrip(t *testing.T) {
	t.Parallel()

	end, refused := goodRecord(), goodRecord()
	end.Part, end.Status, end.Bytes = jobproxy.PartEnd, 200, 12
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

	if op := b.Operation(); op != jobproxy.OperationPlan {
		t.Fatalf("Operation = %q; want plan", op)
	}

	got, err := jobproxy.ParseRecordLines(b.Lines())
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

	lines := b.Lines()

	for name, changed := range map[string][]byte{
		"not JSON":          []byte("x\n"),
		"unknown field":     bytes.Replace(lines, []byte(`{"id"`), []byte(`{"header":"x","id"`), 1),
		"a second object":   bytes.Replace(lines, []byte("}\n"), []byte("} {}\n"), 1),
		"a repeated key":    bytes.Replace(lines, []byte(`{"id":1`), []byte(`{"id":7,"id":1`), 1),
		"a key in capitals": bytes.Replace(lines, []byte(`{"id"`), []byte(`{"HOST":"x","id"`), 1),
		"another time zone": bytes.Replace(lines, []byte("T10:00:00Z"), []byte("T11:00:00+01:00"), 1),
		"no line end":       bytes.TrimSuffix(lines, []byte("\n")),
		"hostile host":      bytes.Replace(lines, []byte("api.example.com"), []byte(`a\nb`), 1),
		"query in a path":   bytes.Replace(lines, []byte("/v1/items"), []byte("/v1?x=1"), 1),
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

// TestRecordBatchParts checks that a batch holds one start and one end, or one
// refusal, for each request.
func TestRecordBatchParts(t *testing.T) {
	t.Parallel()

	const start, end, refused = jobproxy.PartStart, jobproxy.PartEnd, jobproxy.PartRefused

	for _, tt := range []struct {
		parts []jobproxy.RecordPart
		ok    bool
	}{
		{[]jobproxy.RecordPart{start}, true},
		{[]jobproxy.RecordPart{end}, true},
		{[]jobproxy.RecordPart{start, end}, true},
		{[]jobproxy.RecordPart{end, start}, false},
		{[]jobproxy.RecordPart{start, start}, false},
		{[]jobproxy.RecordPart{end, end}, false},
		{[]jobproxy.RecordPart{refused, refused}, false},
		{[]jobproxy.RecordPart{refused, end}, false},
		{[]jobproxy.RecordPart{start, refused}, false},
		{[]jobproxy.RecordPart{start, end, end}, false},
	} {
		records := make([]jobproxy.Record, 0, len(tt.parts))

		for _, p := range tt.parts {
			r := goodRecord()
			r.Part = p

			if p == refused {
				r.Reason = jobproxy.RecordReasonNoRuleHost
			}

			records = append(records, r)
		}

		_, err := jobproxy.NewRecordBatch(records)
		if (err == nil) != tt.ok || (err != nil && !strings.HasSuffix(err.Error(), ": id")) {
			t.Errorf("the parts %v of one request = %v; want ok %t", tt.parts, err, tt.ok)
		}
	}
}

// TestRecordBatchSize checks that a batch that the store cannot hold is
// refused, and that the paths of a step do not grow in the stored form.
func TestRecordBatchSize(t *testing.T) {
	t.Parallel()

	const count = 300

	records := make([]jobproxy.Record, count)
	for i := range records {
		records[i] = goodRecord()
		records[i].ID, records[i].Path = int64(i)+1, "/"+strings.Repeat("&", 1000)
	}

	b, err := jobproxy.NewRecordBatch(records)
	if err != nil || len(b.Lines()) > count*1500 {
		t.Errorf("NewRecordBatch = %v with %d bytes; want the short form of the paths", err, len(b.Lines()))
	}

	records = make([]jobproxy.Record, jobproxy.MaxBatchRecords)
	for i := range records {
		records[i] = goodRecord()
		records[i].ID, records[i].Path = int64(i)+1, "/"+strings.Repeat("a", 1500)
	}

	if _, err = jobproxy.NewRecordBatch(records); !errors.Is(err, jobproxy.ErrRecord) {
		t.Errorf("a batch above %d bytes = %v; want ErrRecord", jobproxy.MaxBatchBytes, err)
	}
}
