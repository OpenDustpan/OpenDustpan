package runnerapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// recordsRefusedAction is the action of the entry of a refused batch.
const recordsRefusedAction = "runner.proxy-records.refused"

// marker is a text that a hostile batch holds and that no answer and no audit
// entry may show.
const marker = "hostile-marker"

// recordsPath returns the path of the batch seq.
func recordsPath(seq string) string {
	return strings.NewReplacer("{seq}", seq).Replace(protocol.PathProxyRecords)
}

// goodRecord is one valid record as JSON.
const goodRecord = `{"id":1,"part":"refused","time":"2026-12-21T10:00:00Z","operation":"plan","mode":"inspect",` +
	`"method":"GET","host":"api.example.com","path":"/v1","rule":"","reason":"no-rule-matched","status":403,"bytes":9}`

// batchOf returns the body of a batch of the records.
func batchOf(records ...string) []byte {
	return []byte(`{"records":[` + strings.Join(records, ",") + `]}`)
}

// newRecordsEnv returns a proxyEnv whose unit has a proxy rule. The server opens a proxy
// log only for such a unit.
func newRecordsEnv(t *testing.T) *proxyEnv {
	t.Helper()

	p := newProxyEnv(t)
	p.saveProxyRule()

	return p
}

// recordsCall returns a call with the raw body to the path of the batch seq.
func recordsCall(l *launcher, seq string, body []byte) lcall {
	c := l.post(recordsPath(seq), nil)
	c.body = body

	return c
}

// TestProxyRecords sends batches with a live proxy session: the first one, the
// same one again, the next one, and a stored number with other records.
func TestProxyRecords(t *testing.T) {
	t.Parallel()

	p := newRecordsEnv(t)
	proxy, resp := p.openProxy()

	if got := p.jobs.proxyOpen; got.Session != proxy.id || "sha256:"+got.RulesDigest != resp.Assignment.RulesDigest {
		t.Fatalf("the open of the proxy log = %+v, want the session and the digest of the answer", got)
	}

	other := strings.Replace(goodRecord, `"id":1`, `"id":2`, 1)

	for i, tt := range []struct {
		seq    string
		record string
		status int
		stored int
	}{
		{"0", goodRecord, http.StatusNoContent, 1},
		{"0", goodRecord, http.StatusNoContent, 1},
		{"1", other, http.StatusNoContent, 2},
		{"0", other, http.StatusConflict, 2},
		{"3", other, http.StatusBadRequest, 2},
	} {
		status, body := proxy.do(recordsCall(proxy, tt.seq, batchOf(tt.record)))
		if status != tt.status {
			t.Errorf("batch %d = %d %s, want %d", i, status, body, tt.status)
		}

		if got := len(p.jobs.proxyBatches()); got != tt.stored {
			t.Errorf("batch %d: %d batches stored, want %d", i, got, tt.stored)
		}
	}

	if c, b := p.jobs.proxyChunks, p.jobs.proxyBytes; c != 50_000 || b != 256<<20 {
		t.Errorf("the caps of the proxy log = %d batches and %d bytes, want 50000 and 256 MiB", c, b)
	}

	// The server stores its own encoding of the record.
	if got := p.jobs.proxyBatches()[0]; got != goodRecord+"\n" {
		t.Errorf("stored = %s, want %s", got, goodRecord)
	}
}

// TestProxyRecordsHostileBatches is the hostile table of the handler. Each
// batch is refused with 400, no batch is stored, the refusal has one audit
// entry, and the hostile text is in neither the answer nor the entry.
//
// Guards under test: the number, the size, the decode, the number of
// records and the check of each field.
func TestProxyRecordsHostileBatches(t *testing.T) {
	t.Parallel()

	field := func(old, replacement string) []byte {
		return batchOf(strings.Replace(goodRecord, old, replacement, 1))
	}

	many := slices.Repeat([]string{goodRecord}, protocol.MaxProxyRecords+1)

	for name, tt := range map[string]struct {
		seq    string
		body   []byte
		reason string
	}{
		"negative number":   {"-1", batchOf(goodRecord), "batch-number"},
		"number with plus":  {"+0", batchOf(goodRecord), "batch-number"},
		"number with zeros": {"00", batchOf(goodRecord), "batch-number"},
		"number is text":    {marker, batchOf(goodRecord), "batch-number"},
		"number above the limit": {
			strconv.Itoa(protocol.MaxProxyRecordBatches), batchOf(goodRecord), "batch-number",
		},
		"body over the limit": {
			"0", append(batchOf(goodRecord), bytes.Repeat([]byte(" "), protocol.MaxProxyRecordsBody)...), "body-too-large",
		},
		"empty body":            {"0", nil, "body-decode"},
		"not JSON":              {"0", []byte(marker), "body-decode"},
		"a second value":        {"0", append(batchOf(goodRecord), batchOf(goodRecord)...), "body-decode"},
		"other letter case":     {"0", field(`"host"`, `"Host"`), "body-decode"},
		"the same key twice":    {"0", field(`"id":1`, `"id":1,"id":2`), "body-decode"},
		"bytes that no text is": {"0", field(`api.example.com`, "\xff\xfe"), "body-decode"},
		"no records":            {"0", batchOf(), "record-invalid"},
		"null records":          {"0", []byte(`{"records":null}`), "record-invalid"},
		"too many records":      {"0", batchOf(many...), "record-invalid"},
		"unknown part":          {"0", field(`"refused"`, `"`+marker+`"`), "record-invalid"},
		"unknown reason":        {"0", field(`"no-rule-matched"`, `"`+marker+`"`), "record-invalid"},
		"line break in host":    {"0", field(`api.example.com`, `a\n`+marker), "record-invalid"},
		"query in the path":     {"0", field(`"/v1"`, `"/v1?token=`+marker+`"`), "record-invalid"},
		"a second bad record": {
			"0", batchOf(goodRecord, strings.Replace(goodRecord, `"bytes":9`, `"bytes":-9`, 1)), "record-invalid",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRecordsEnv(t)
			proxy, _ := p.openProxy()

			status, body := proxy.do(recordsCall(proxy, tt.seq, tt.body))
			if status != http.StatusBadRequest || codeOf(t, body) != protocol.ErrorInvalid {
				t.Errorf("answer = %d %s, want 400 invalid", status, body)
			}

			checkRefusedBatch(t, p, string(body), tt.reason)
		})
	}
}

// TestProxyRecordsDropUnknownFields checks a field of a later release: the server stores
// the batch of the session without the field, and no log or audit entry has its value.
//
// Guards under test: the decode into the known fields, and the claim of the session.
func TestProxyRecordsDropUnknownFields(t *testing.T) {
	t.Parallel()

	for name, body := range map[string][]byte{
		"in a record": batchOf(strings.Replace(goodRecord, `"id":1`, `"id":1,"`+marker+`":"`+marker+`"`, 1)),
		"a claim":     []byte(`{"claim":"` + marker + `","records":[` + goodRecord + `]}`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRecordsEnv(t)
			proxy, _ := p.openProxy()

			if status, answer := proxy.do(recordsCall(proxy, "0", body)); status != http.StatusNoContent {
				t.Fatalf("answer = %d %s, want 204", status, answer)
			}

			if got := p.jobs.proxyBatches(); len(got) != 1 || got[0] != goodRecord+"\n" {
				t.Errorf("stored = %v, want only the known fields", got)
			}

			if entries := p.audit.entriesOf(recordsRefusedAction); len(entries) != 0 {
				t.Errorf("entries = %+v, want no refusal", entries)
			}

			checkUnknownFieldLog(t, p)
		})
	}
}

// TestProxyRecordsNeedEachField renames each field of a record, and sends it with null. The
// server refuses the batch: it must not store an absent field as empty or as 0.
//
// Guard under test: complete in recordsOf.
func TestProxyRecordsNeedEachField(t *testing.T) {
	t.Parallel()

	// The end of an allowed request can have no rule, no mode and no reason, so only the guard
	// refuses it.
	var fields map[string]any
	if err := json.Unmarshal([]byte(goodRecord), &fields); err != nil {
		t.Fatal(err)
	}

	fields["part"], fields["reason"] = "end", ""

	if len(fields) != reflect.TypeFor[protocol.ProxyRecord]().NumField() {
		t.Fatalf("the record of the test has %d fields, want each field of the protocol", len(fields))
	}

	for name := range fields {
		renamed, null := maps.Clone(fields), maps.Clone(fields)
		renamed[name+"x"], null[name] = renamed[name], nil
		delete(renamed, name)

		for kind, record := range map[string]map[string]any{"renamed": renamed, "null": null} {
			t.Run(name+" "+kind, func(t *testing.T) {
				t.Parallel()

				raw, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}

				p := newProxyEnv(t)
				proxy, _ := p.openProxy()

				status, body := proxy.do(recordsCall(proxy, "0", batchOf(string(raw))))
				if status != http.StatusBadRequest || codeOf(t, body) != protocol.ErrorInvalid {
					t.Errorf("answer = %d %s, want 400 invalid", status, body)
				}

				checkRefusedBatch(t, p, string(body), "record-invalid")
			})
		}
	}
}

// checkUnknownFieldLog checks that the log has the number of the unknown fields, and that
// no log line and no audit entry holds the marker.
func checkUnknownFieldLog(t *testing.T, p *proxyEnv) {
	t.Helper()

	logs := p.logs.String()
	if !strings.Contains(logs, "the server ignored fields of a runner protocol request") {
		t.Error("no log line has the number of the unknown fields")
	}

	p.audit.mu.Lock()
	defer p.audit.mu.Unlock()

	if len(p.audit.entries) == 0 {
		t.Error("the audit log is empty, so the check below shows nothing")
	}

	if strings.Contains(logs, marker) || strings.Contains(fmt.Sprintf("%+v", p.audit.entries), marker) {
		t.Error("a log line or an audit entry has the name or the value of the unknown field")
	}
}

// checkRefusedBatch checks that nothing is stored, that one audit entry and one log
// line have the reason, and that no text shows the marker.
//
// Guard under test: writeRefusal in refuseProxyRecords.
func checkRefusedBatch(t *testing.T, p *proxyEnv, answer, reason string) {
	t.Helper()

	if got := p.jobs.proxyBatches(); len(got) != 0 {
		t.Errorf("stored = %v, want nothing", got)
	}

	entries := p.audit.entriesOf(recordsRefusedAction)
	if len(entries) != 1 || !strings.Contains(entries[0].Reason, "reason "+reason+";") {
		t.Fatalf("entries = %+v, want one with the reason %s", entries, reason)
	}

	logs := p.logs.String()
	if levels := refusedLevels(logs); len(levels) != 1 || levels[0] != "WARN" ||
		!strings.Contains(logs, " reason="+reason) || strings.Contains(logs, marker) {
		t.Errorf("the log is %s, want one refusal with the reason %s and no hostile text", logs, reason)
	}

	if strings.Contains(answer, marker) || strings.Contains(fmt.Sprintf("%+v", entries), marker) {
		t.Errorf("the answer %s or the entry %+v holds the hostile text", answer, entries)
	}
}

// TestProxyRecordsRefusesOtherCallers is the hostile table of the protocol:
// only the live proxy session of the claim sends records.
func TestProxyRecordsRefusesOtherCallers(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		run    func(p *proxyEnv) (int, []byte)
		status int
		code   string
	}{
		"launcher session": {
			run: func(p *proxyEnv) (int, []byte) {
				p.openProxy()
				l := p.launch()

				return l.do(recordsCall(l, "0", batchOf(goodRecord)))
			},
			status: http.StatusForbidden, code: protocol.ErrorWrongSessionKind,
		},
		"runner key": {
			run: func(p *proxyEnv) (int, []byte) {
				p.openProxy()

				return p.runner.call(recordsPath("0"), nil)
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		"no proof": {
			run: func(p *proxyEnv) (int, []byte) {
				p.openProxy()

				return p.runner.raw(recordsPath("0"), nil, "0.4.0")
			},
			status: http.StatusUnauthorized, code: protocol.ErrorBadProof,
		},
		"after the takeover": {
			run: func(p *proxyEnv) (int, []byte) {
				proxy, _ := p.openProxy()
				p.takeOver()

				return proxy.do(recordsCall(proxy, "0", batchOf(goodRecord)))
			},
			status: http.StatusConflict, code: protocol.ErrorClaimLost,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRecordsEnv(t)

			if status, body := tt.run(p); status != tt.status || codeOf(t, body) != tt.code {
				t.Errorf("answer = %d %s, want %d %s", status, body, tt.status, tt.code)
			}

			if got := p.jobs.proxyBatches(); len(got) != 0 {
				t.Errorf("stored = %v, want nothing", got)
			}
		})
	}
}

// TestProxyRecordsRecorderErrors checks the answer to each error of the
// recorder. A lost claim keeps its own answer, because the job proxy must stop.
func TestProxyRecordsRecorderErrors(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		err    error
		status int
		code   string
		reason string
	}{
		"cap": {
			&job.LogCapError{Cap: job.LogCapStepBytes, Limit: 1, Phase: 0}, http.StatusBadRequest, protocol.ErrorInvalid, "log-cap",
		},
		"other records": {
			fmt.Errorf("%w: other", job.ErrConflict), http.StatusConflict, protocol.ErrorConflict, "hash-mismatch",
		},
		"another log": {
			fmt.Errorf("%w: other", job.ErrInvalid), http.StatusBadRequest, protocol.ErrorInvalid, "log-refused",
		},
		"not the next": {
			&job.ChunkError{Rule: job.ChunkOutOfOrder, Next: 0}, http.StatusBadRequest, protocol.ErrorInvalid, "out-of-order",
		},
		"a request after the end": {
			fmt.Errorf("late: %w", job.ErrLateRequest), http.StatusBadRequest, protocol.ErrorRequestAfterEnd, "late",
		},
		"lost claim":  {job.ErrClaimLost, http.StatusConflict, protocol.ErrorClaimLost, ""},
		"no database": {namespace.ErrUnavailable, http.StatusServiceUnavailable, protocol.ErrorUnavailable, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			p := newRecordsEnv(t)
			proxy, _ := p.openProxy()
			p.jobs.failure["proxy-append"] = tt.err

			status, body := proxy.do(recordsCall(proxy, "0", batchOf(goodRecord)))
			if status != tt.status || codeOf(t, body) != tt.code {
				t.Errorf("answer = %d %s, want %d %s", status, body, tt.status, tt.code)
			}

			entries := p.audit.entriesOf(recordsRefusedAction)
			if tt.reason == "" && len(entries) != 0 {
				t.Errorf("entries = %+v, want none", entries)
			}

			if tt.reason != "" && (len(entries) != 1 || !strings.Contains(entries[0].Reason, tt.reason)) {
				t.Errorf("entries = %+v, want one with the reason %s", entries, tt.reason)
			}
		})
	}
}

// TestProxySessionNeedsAProxyLog checks that a job proxy gets no assignment
// when the server cannot open its proxy log: no request passes with no record.
func TestProxySessionNeedsAProxyLog(t *testing.T) {
	t.Parallel()

	p := newRecordsEnv(t)
	p.jobs.failure["proxy-open"] = namespace.ErrUnavailable

	status, body := p.proxyExchange(p.newExchange(p.proxyHandoff()))
	if status != http.StatusServiceUnavailable || strings.Contains(string(body), "assignment") {
		t.Errorf("answer = %d %s, want 503 with no assignment", status, body)
	}
}

// TestProxyRecordsRateLimit checks that a proxy session has the rate limit of each
// session, and that a refused batch is not stored.
//
// Guard under test: the session rate limit for a proxy session.
func TestProxyRecordsRateLimit(t *testing.T) {
	t.Parallel()

	p := newRecordsEnv(t)
	proxy, _ := p.openProxy()

	// The limit is 50 in one second of the clock, and the count starts again in the next
	// second. The clock of the server goes back to the start of the same second before
	// each batch, so a slow batch does not reach the next second.
	const enough = 500

	start := p.clock.now().Truncate(time.Second).Add(time.Second)

	for range enough {
		p.clock.advance(start.Sub(p.clock.now()))

		status, body := proxy.do(recordsCall(proxy, "0", batchOf(goodRecord)))
		if status == http.StatusTooManyRequests {
			return
		}

		if status != http.StatusNoContent {
			t.Fatalf("batch = %d %s, want 204", status, body)
		}
	}

	t.Errorf("%d batches with no 429", enough)
}
