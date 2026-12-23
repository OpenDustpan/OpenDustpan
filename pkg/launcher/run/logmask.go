package run

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// LogMask masks the tokens of a run in the log of the launcher: the handoff
// token, and the job token and the git token of each step. Run adds each token
// when it gets it. A LogMask is safe for concurrent use.
//
// The caller puts Writer below its logger, before it gives the logger to
// anything, and sets Config.LogMask. Then no record goes around the mask.
type LogMask struct {
	mu sync.Mutex
	// forms holds each token and its escaped forms, the longest first, so that
	// a token that starts with another token is masked whole.
	forms []string
	// replacer replaces forms in one pass, so that it never reads the text that it
	// wrote. Nil means no token.
	replacer *strings.Replacer
}

// minMaskedToken is the length of the shortest token that the launcher accepts,
// in bytes. The mask of a shorter one would replace parts of common words, and
// the log would show where they are. The tokens of the server have 40 bytes or
// more, and the git tokens of GitHub too, the only Git host that gives one.
const minMaskedToken = 16

// ErrShortToken reports a token that is too short for the mask of the log.
var ErrShortToken = fmt.Errorf("the token has fewer than %d characters, so the log cannot mask it", minMaskedToken)

// NewLogMask returns a mask with no token.
func NewLogMask() *LogMask { return &LogMask{mu: sync.Mutex{}, forms: nil, replacer: nil} }

// Writer returns a writer that masks the tokens in each write to next. It sees
// the bytes of the log, so it covers the message, the keys, the names of groups
// and each value that the handler writes as text, with the escapes of JSON and of
// Go quoting. It does not find a token in another form: a JSON handler writes a
// []byte in base64, and a text handler writes a []byte in a struct as numbers. It
// does not find a part of a token. Do not log such a value. A token must be in one write: a handler of log/slog
// writes a record in one write.
func (m *LogMask) Writer(next io.Writer) io.Writer { return &maskWriter{next: next, mask: m} }

// add adds token. It adds no empty token. It returns ErrShortToken for a token of
// fewer than minMaskedToken bytes, and the caller must not use that token. A nil
// receiver masks nothing.
func (m *LogMask) add(token string) error {
	if token == "" {
		return nil
	}

	if len(token) < minMaskedToken {
		return ErrShortToken
	}

	if m == nil {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	for _, form := range escapedForms(token) {
		if !slices.Contains(m.forms, form) {
			m.forms = append(m.forms, form)
		}
	}

	slices.SortFunc(m.forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })

	var pairs []string
	for _, form := range m.forms {
		pairs = append(pairs, form, launcher.MaskText)
	}

	// At one position, a Replacer takes the first pair that matches.
	m.replacer = strings.NewReplacer(pairs...)

	return nil
}

// addCredentials adds the job token and the git token of a step. An error wraps
// ErrShortToken and names the token.
func (m *LogMask) addCredentials(creds *protocol.CredentialsResponse) error {
	if err := m.add(creds.Token); err != nil {
		return fmt.Errorf("the job token is not valid: %w", err)
	}

	if creds.Git != nil {
		if err := m.add(creds.Git.Token); err != nil {
			return fmt.Errorf("the git token is not valid: %w", err)
		}
	}

	return nil
}

// text returns s with launcher.MaskText in place of each token.
func (m *LogMask) text(s string) string {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.replacer == nil {
		return s
	}

	return m.replacer.Replace(s)
}

// escapes is the number of times that a value can be escaped on its way to the
// log: an error quotes it, and the handler quotes the text of the error.
const escapes = 2

// escapedForms returns token and the forms that JSON and Go quoting give it.
func escapedForms(token string) []string {
	forms := []string{token}

	for range escapes {
		for _, form := range slices.Clone(forms) {
			for _, escape := range []func(string) string{quoteEscape, asciiEscape, jsonEscape, htmlEscape} {
				if escaped := escape(form); !slices.Contains(forms, escaped) {
					forms = append(forms, escaped)
				}
			}
		}
	}

	return forms
}

// quoteEscape returns s as strconv.Quote writes it, with no outer quotes.
func quoteEscape(s string) string { return unquoted(strconv.Quote(s)) }

// asciiEscape returns s as strconv.QuoteToASCII writes it, with no outer quotes.
func asciiEscape(s string) string { return unquoted(strconv.QuoteToASCII(s)) }

// jsonEscape returns s as a JSON encoder with no HTML escape writes it.
func jsonEscape(s string) string {
	var out strings.Builder

	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(s); err != nil {
		return s
	}

	return unquoted(strings.TrimSuffix(out.String(), "\n"))
}

// htmlEscape returns s as json.Marshal writes it.
func htmlEscape(s string) string {
	raw, err := json.Marshal(s)
	if err != nil {
		return s
	}

	return unquoted(string(raw))
}

// unquoted returns s with no outer quotes.
func unquoted(s string) string { return strings.TrimSuffix(strings.TrimPrefix(s, `"`), `"`) }

// maskWriter is the writer of LogMask.Writer.
type maskWriter struct {
	next io.Writer
	mask *LogMask
}

// Write implements io.Writer.
func (w *maskWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.next, w.mask.text(string(p))); err != nil {
		return 0, fmt.Errorf("write the masked log: %w", err)
	}

	return len(p), nil
}

// maskHandler is an slog.Handler that masks the tokens in each record before
// next gets it. It writes the text of an error or of a fmt.Stringer, and it
// leaves out each other value that is not a basic kind of slog: next could
// write a token in it in a form that the mask does not know.
//
// Defense in depth: the errors of the session package hold no text of an
// answer, and the launcher binary has LogMask.Writer below its logger. This
// layer does not rely on them, so that a caller of Run with a plain logger has
// a mask too.
type maskHandler struct {
	next slog.Handler
	mask *LogMask
}

var _ slog.Handler = (*maskHandler)(nil)

// Enabled implements slog.Handler.
func (h *maskHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle implements slog.Handler.
func (h *maskHandler) Handle(ctx context.Context, r slog.Record) error {
	masked := slog.NewRecord(r.Time, r.Level, h.mask.text(r.Message), r.PC)

	r.Attrs(func(a slog.Attr) bool {
		masked.AddAttrs(h.attr(a))

		return true
	})

	if err := h.next.Handle(ctx, masked); err != nil {
		return fmt.Errorf("write the log record: %w", err)
	}

	return nil
}

// WithAttrs implements slog.Handler.
func (h *maskHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &maskHandler{next: h.next.WithAttrs(h.attrs(attrs)), mask: h.mask}
}

// WithGroup implements slog.Handler.
func (h *maskHandler) WithGroup(name string) slog.Handler {
	return &maskHandler{next: h.next.WithGroup(h.mask.text(name)), mask: h.mask}
}

func (h *maskHandler) attrs(attrs []slog.Attr) []slog.Attr {
	masked := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		masked = append(masked, h.attr(a))
	}

	return masked
}

// attr masks the key and the value of a.
func (h *maskHandler) attr(a slog.Attr) slog.Attr {
	value := a.Value.Resolve()

	switch value.Kind() {
	case slog.KindBool, slog.KindDuration, slog.KindFloat64, slog.KindInt64, slog.KindTime, slog.KindUint64:
	case slog.KindGroup:
		value = slog.GroupValue(h.attrs(value.Group())...)
	case slog.KindString:
		value = slog.StringValue(h.mask.text(value.String()))
	case slog.KindAny, slog.KindLogValuer:
		value = slog.StringValue(h.mask.text(anyText(value.Any())))
	default:
		value = slog.StringValue(leftOut(value.Any()))
	}

	return slog.Attr{Key: h.mask.text(a.Key), Value: value}
}

// anyText returns the text of an error, a fmt.Stringer or a []byte, and else a
// text that names the type only. A method that panics, for example of a nil
// pointer, gives that text too: a log call must not stop the launcher.
func anyText(v any) string {
	text := leftOut(v)

	func() {
		defer func() {
			if recover() != nil {
				return
			}
		}()

		text = methodText(v)
	}()

	return text
}

// methodText is anyText for a value whose methods do not panic.
func methodText(v any) string {
	switch t := v.(type) {
	case nil:
		return "<nil>"
	case error:
		return t.Error()
	case fmt.Stringer:
		return t.String()
	case []byte:
		return string(t)
	default:
		return leftOut(v)
	}
}

// leftOut returns the text in place of a value that the log does not write.
func leftOut(v any) string { return fmt.Sprintf("[%T left out]", v) }

// notValidName is in an audit record in place of a claim or a step whose name
// is not valid. The name comes from the server, and a reader needs no text that
// no real claim or step has.
const notValidName = "[not valid]"

// maxAuditText is the length of the longest reason in an audit record, in bytes.
const maxAuditText = 512

// maskAudit is the StepAudit that Run writes to. It gives next a claim and a
// step of the valid form only, and a reason and a comm name that are masked and
// cut to maxAuditText.
//
// Defense in depth: the logger of the launcher binary masks the same records.
// This layer does not rely on it, because next can write to any place.
type maskAudit struct {
	next StepAudit
	mask *LogMask
}

var _ StepAudit = (*maskAudit)(nil)

// RecordStepRefusal implements StepAudit.
func (a *maskAudit) RecordStepRefusal(ctx context.Context, claim, step, reason string) error {
	if err := a.next.RecordStepRefusal(ctx, a.claim(claim), a.name(step), a.text(reason)); err != nil {
		return fmt.Errorf("write the refusal of the step: %w", err)
	}

	return nil
}

// RecordSweepKill implements StepAudit.
func (a *maskAudit) RecordSweepKill(ctx context.Context, claim, step string, kill SweepKill) error {
	kill.Comm = a.text(kill.Comm)

	if err := a.next.RecordSweepKill(ctx, a.claim(claim), a.name(step), kill); err != nil {
		return fmt.Errorf("write the end of a process: %w", err)
	}

	return nil
}

// RecordSweepFailure implements StepAudit.
func (a *maskAudit) RecordSweepFailure(ctx context.Context, claim, step, reason string) error {
	if err := a.next.RecordSweepFailure(ctx, a.claim(claim), a.name(step), a.text(reason)); err != nil {
		return fmt.Errorf("write the failure of the sweep: %w", err)
	}

	return nil
}

// claim returns the claim, a job and a phase, when both have the valid form.
func (a *maskAudit) claim(claim string) string {
	jobID, phase, _ := strings.Cut(claim, "/")
	if !job.ValidStepName(jobID) || !job.ValidStepName(phase) {
		return notValidName
	}

	return a.mask.text(claim)
}

// name returns the step name when it has the valid form or is empty: a refusal
// of the whole claim names no step.
func (a *maskAudit) name(step string) string {
	if step != "" && !job.ValidStepName(step) {
		return notValidName
	}

	return a.mask.text(step)
}

// text masks s and then cuts it, so that the cut leaves no part of a token.
func (a *maskAudit) text(s string) string {
	s = a.mask.text(s)
	if len(s) <= maxAuditText {
		return s
	}

	end := maxAuditText
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}

	return s[:end] + "..."
}
