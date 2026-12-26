package proxyrecord_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// goodRecord returns a record that passes each check.
func goodRecord() proxyrecord.Record {
	return proxyrecord.Record{
		ID:   1,
		Part: proxyrecord.PartStart,
		Time: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
		Operation: proxyrecord.Operation(
			jobproxy.OperationPlan,
		),
		Mode:   proxyrecord.Mode(jobproxy.ModeInspect),
		Method: "GET",
		Host:   "api.example.com:443",
		Path:   "/v1/items",
		Rule:   "example",
		Reason: proxyrecord.RecordReasonNone,
		Status: 0,
		Bytes:  0,
	}
}

func TestNewRecordBatchRefusesHostileFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, field string
		change      func(r *proxyrecord.Record)
	}{
		{"zero id", "id", func(r *proxyrecord.Record) { r.ID = 0 }},
		{"negative id", "id", func(r *proxyrecord.Record) { r.ID = -1 }},
		{"unknown part", "part", func(r *proxyrecord.Record) { r.Part = "middle" }},
		{"no part", "part", func(r *proxyrecord.Record) { r.Part = "" }},
		{"no time", "time", func(r *proxyrecord.Record) { r.Time = time.Time{} }},
		{"year 10000", "time", func(r *proxyrecord.Record) { r.Time = r.Time.AddDate(8000, 0, 0) }},
		{"unknown operation", "operation", func(r *proxyrecord.Record) { r.Operation = "read" }},
		{"unknown mode", "mode", func(r *proxyrecord.Record) { r.Mode = "open" }},
		{"method with a line break", "method", func(r *proxyrecord.Record) { r.Method = "GET\nX" }},
		{"long method", "method", func(r *proxyrecord.Record) { r.Method = strings.Repeat("A", 33) }},
		{"host with a line break", "host", func(r *proxyrecord.Record) { r.Host = "a.example.com\r\nx" }},
		{"host with user info", "host", func(r *proxyrecord.Record) { r.Host = "user@example.com" }},
		{"host that is not ASCII", "host", func(r *proxyrecord.Record) { r.Host = "ex\u0430mple.com" }},
		{"long host", "host", func(r *proxyrecord.Record) { r.Host = strings.Repeat("a", 262) }},
		{"path with a query", "path", func(r *proxyrecord.Record) { r.Path = "/v1?token=secret-value" }},
		{"path with dots", "path", func(r *proxyrecord.Record) { r.Path = "/v1/../x" }},
		{"path with a control character", "path", func(r *proxyrecord.Record) { r.Path = "/v1/\x1b[2J" }},
		{"rule with a space", "rule", func(r *proxyrecord.Record) { r.Rule = "a b" }},
		{"long rule", "rule", func(r *proxyrecord.Record) { r.Rule = strings.Repeat("a", 65) }},
		{"free text in the reason", "reason", func(r *proxyrecord.Record) { r.Reason = "Authorization: secret-value" }},
		{"negative status", "status", func(r *proxyrecord.Record) { r.Status = -1 }},
		{"status of four digits", "status", func(r *proxyrecord.Record) { r.Status = 1000 }},
		{"a time that is year 0 in UTC", "time", func(r *proxyrecord.Record) {
			r.Time = time.Date(1, 1, 1, 0, 30, 0, 0, time.FixedZone("", 3600))
		}},
		{"a time that is year 10000 in UTC", "time", func(r *proxyrecord.Record) {
			r.Time = time.Date(9999, 12, 31, 23, 30, 0, 0, time.FixedZone("", -3600))
		}},
		{"a start with a reason", "reason", func(r *proxyrecord.Record) { r.Reason = proxyrecord.RecordReasonTimeout }},
		{"a start with a status", "status", func(r *proxyrecord.Record) { r.Status = 200 }},
		{"a start with bytes", "bytes", func(r *proxyrecord.Record) { r.Bytes = 1 }},
		{"a refusal with no reason", "reason", func(r *proxyrecord.Record) { r.Part = proxyrecord.PartRefused }},
		{
			"another operation",
			"operation",
			func(r *proxyrecord.Record) { r.Operation = proxyrecord.Operation(jobproxy.OperationApply) },
		},
		{"negative bytes", "bytes", func(r *proxyrecord.Record) { r.Bytes = -1 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bad := goodRecord()
			bad.ID = 2
			tt.change(&bad)

			_, err := proxyrecord.NewRecordBatch([]proxyrecord.Record{goodRecord(), bad})
			if !errors.Is(err, proxyrecord.ErrRecord) || !strings.HasSuffix(err.Error(), "record 1: "+tt.field) {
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

	for _, n := range []int{0, proxyrecord.MaxBatchRecords + 1} {
		records := make([]proxyrecord.Record, n)
		for i := range records {
			records[i] = goodRecord()
			records[i].ID = int64(i) + 1
		}

		if _, err := proxyrecord.NewRecordBatch(records); !errors.Is(err, proxyrecord.ErrRecord) {
			t.Errorf("a batch of %d records = %v; want ErrRecord", n, err)
		}
	}
}

func TestRecordBatchKeepsItsOwnRecords(t *testing.T) {
	t.Parallel()

	records := []proxyrecord.Record{goodRecord()}

	b, err := proxyrecord.NewRecordBatch(records)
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
	end.Part, end.Status, end.Bytes = proxyrecord.PartEnd, 200, 12
	refused.ID, refused.Part, refused.Mode, refused.Rule = 2, proxyrecord.PartRefused, "", ""
	refused.Reason, refused.Status = proxyrecord.RecordReasonNoRuleHost, 403

	want := []proxyrecord.Record{goodRecord(), end, refused}

	b, err := proxyrecord.NewRecordBatch(want)
	if err != nil {
		t.Fatal(err)
	}

	if n := b.Counts(); n != (proxyrecord.RecordCounts{Allowed: 1, Refused: 1}) {
		t.Fatalf("Counts = %+v; want 1 allowed and 1 refused", n)
	}

	b.Records()[0].Host = "changed.example.com"

	if kept := b.Records(); !slices.Equal(kept, want) {
		t.Fatalf("Records = %+v; want the records of the batch, and a copy at each call", kept)
	}

	if op := b.Operation(); op != proxyrecord.Operation(jobproxy.OperationPlan) {
		t.Fatalf("Operation = %q; want plan", op)
	}

	got, err := proxyrecord.ParseRecordLines(b.Lines())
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

	b, err := proxyrecord.NewRecordBatch([]proxyrecord.Record{goodRecord()})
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
		if got, parseErr := proxyrecord.ParseRecordLines(changed); !errors.Is(parseErr, proxyrecord.ErrRecord) {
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

	if _, err := proxyrecord.NewRecordBatch([]proxyrecord.Record{c}); err != nil {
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

	const start, end, refused = proxyrecord.PartStart, proxyrecord.PartEnd, proxyrecord.PartRefused

	for _, tt := range []struct {
		parts []proxyrecord.RecordPart
		ok    bool
	}{
		{[]proxyrecord.RecordPart{start}, true},
		{[]proxyrecord.RecordPart{end}, true},
		{[]proxyrecord.RecordPart{start, end}, true},
		{[]proxyrecord.RecordPart{end, start}, false},
		{[]proxyrecord.RecordPart{start, start}, false},
		{[]proxyrecord.RecordPart{end, end}, false},
		{[]proxyrecord.RecordPart{refused, refused}, false},
		{[]proxyrecord.RecordPart{refused, end}, false},
		{[]proxyrecord.RecordPart{start, refused}, false},
		{[]proxyrecord.RecordPart{start, end, end}, false},
	} {
		records := make([]proxyrecord.Record, 0, len(tt.parts))

		for _, p := range tt.parts {
			r := goodRecord()
			r.Part = p

			if p == refused {
				r.Reason = proxyrecord.RecordReasonNoRuleHost
			}

			records = append(records, r)
		}

		_, err := proxyrecord.NewRecordBatch(records)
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

	records := make([]proxyrecord.Record, count)
	for i := range records {
		records[i] = goodRecord()
		records[i].ID, records[i].Path = int64(i)+1, "/"+strings.Repeat("&", 1000)
	}

	b, err := proxyrecord.NewRecordBatch(records)
	if err != nil || len(b.Lines()) > count*1500 {
		t.Errorf("NewRecordBatch = %v with %d bytes; want the short form of the paths", err, len(b.Lines()))
	}

	records = make([]proxyrecord.Record, proxyrecord.MaxBatchRecords)
	for i := range records {
		records[i] = goodRecord()
		records[i].ID, records[i].Path = int64(i)+1, "/"+strings.Repeat("a", 1500)
	}

	if _, err = proxyrecord.NewRecordBatch(records); !errors.Is(err, proxyrecord.ErrRecord) {
		t.Errorf("a batch above %d bytes = %v; want ErrRecord", proxyrecord.MaxBatchBytes, err)
	}
}
