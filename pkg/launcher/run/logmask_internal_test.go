package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// errQuoted is an error that quotes a token.
var errQuoted = errors.New(`the server answered {"handoffToken":"fake-token-0123"}`)

// lazyToken is a value whose text comes from LogValue.
type lazyToken struct{}

func (lazyToken) LogValue() slog.Value { return slog.StringValue("fake-token-0123") }

// TestMaskHandlerMasksEachPlace gives a token to each place of a record.
func TestMaskHandlerMasksEachPlace(t *testing.T) {
	t.Parallel()

	token := strings.Join([]string{"fake", "token", "0123"}, "-")

	for name, write := range map[string]func(log *slog.Logger){
		"message": func(log *slog.Logger) {
			record := slog.NewRecord(time.Time{}, slog.LevelInfo, "refused "+token, 0)
			if err := log.Handler().Handle(context.Background(), record); err != nil {
				panic(err)
			}
		},
		"error":         func(log *slog.Logger) { log.Info("refused", slog.Any("error", errQuoted)) },
		"text":          func(log *slog.Logger) { log.Info("refused", slog.String("text", token)) },
		"group":         func(log *slog.Logger) { log.Info("refused", slog.Group("g", slog.Any("error", errQuoted))) },
		"LogValuer":     func(log *slog.Logger) { log.Info("refused", slog.Any("value", lazyToken{})) },
		"With":          func(log *slog.Logger) { log.With(slog.Any("error", errQuoted)).Info("refused") },
		"after a group": func(log *slog.Logger) { log.WithGroup("g").Info("refused", slog.Any("error", errQuoted)) },
		"bytes":         func(log *slog.Logger) { log.Info("refused", slog.Any("value", []byte(token))) },
		"key":           func(log *slog.Logger) { log.Info("refused", slog.Attr{Key: token, Value: slog.IntValue(1)}) },
		"key in a group": func(log *slog.Logger) {
			log.Info("refused", slog.Group("g", slog.Attr{Key: token, Value: slog.IntValue(1)}))
		},
		"name of a group": func(log *slog.Logger) {
			log.WithGroup(token).Info("refused", slog.String("text", "x"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			mask := NewLogMask()
			// An empty token must not change the text.
			mask.add("")
			mask.add(token)

			log := slog.New(&maskHandler{next: slog.NewJSONHandler(&out, nil), mask: mask})
			write(log.With(slog.Int("count", 3)))

			got := out.String()
			if strings.Contains(got, token) || strings.Count(got, "[masked]") != 1 {
				t.Errorf("the record holds the token or no mask: %s", got)
			}

			if !strings.Contains(got, "refused") || !strings.Contains(got, `"count":3`) {
				t.Errorf("the record lost a part that is no token: %s", got)
			}
		})
	}
}

// pointedToken holds a token behind a pointer.
type pointedToken struct{ Token *string }

// brokenError is an error whose method panics for a nil pointer.
type brokenError struct{ text string }

func (e *brokenError) Error() string { return e.text }

// TestMaskHandlerLeavesOutOtherValues checks that the handler writes the type
// only of a value whose text it cannot know.
func TestMaskHandlerLeavesOutOtherValues(t *testing.T) {
	t.Parallel()

	token := "fake-token-0123"

	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"list":              {[]string{token}, "[[]string left out]"},
		"pointer in struct": {pointedToken{&token}, "[run.pointedToken left out]"},
		"bytes in struct":   {struct{ B []byte }{[]byte(token)}, "left out]"},
		"nil error":         {(*brokenError)(nil), "[*run.brokenError left out]"},
		"nil":               {nil, "<nil>"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			// The mask knows no token, so only the rule for the kind can stop it.
			log := slog.New(&maskHandler{next: slog.NewTextHandler(&out, nil), mask: NewLogMask()})
			log.Info("refused", slog.Any("value", tc.value))

			if got := out.String(); strings.Contains(got, token) || !strings.Contains(got, tc.want) {
				t.Errorf("record = %q, want %q and no token", got, tc.want)
			}
		})
	}
}

// TestLogMaskFindsEscapedForms checks a token with characters that JSON, Go
// quoting and the handler of the log escape.
func TestLogMaskFindsEscapedForms(t *testing.T) {
	t.Parallel()

	const token = `fake"to\ken<&>é` + "\t0123"

	raw, err := json.Marshal(map[string]string{"token": token})
	if err != nil {
		t.Fatal(err)
	}

	for name, text := range map[string]string{
		"plain": token, "JSON": string(raw), "quoted": strconv.Quote(token), "quoted ASCII": strconv.QuoteToASCII(token),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			mask := NewLogMask()
			mask.add(token)
			// A token that starts with the other one must be masked whole.
			mask.add(token + "-tail")

			var handled, written bytes.Buffer

			slog.New(&maskHandler{next: slog.NewTextHandler(&handled, nil), mask: mask}).
				Info("refused", slog.String("text", text+"-tail"))
			slog.New(slog.NewTextHandler(mask.Writer(&written), nil)).Info("refused", slog.String("text", text))

			for layer, got := range map[string]string{"handler": handled.String(), "writer": written.String()} {
				if strings.Contains(got, "0123") || !strings.Contains(got, launcher.MaskText) {
					t.Errorf("%s: the log holds the token or no mask: %s", layer, got)
				}
			}

			if name == "plain" && strings.Contains(handled.String(), "-tail") {
				t.Errorf("the log holds the end of the longer token: %s", handled.String())
			}
		})
	}
}

// auditValues is a StepAudit that keeps the text of each record.
type auditValues struct{ got []string }

func (a *auditValues) RecordStepRefusal(_ context.Context, claim, step, reason string) error {
	a.got = append(a.got, claim, step, reason)

	return nil
}

func (a *auditValues) RecordSweepKill(_ context.Context, claim, step string, kill SweepKill) error {
	a.got = append(a.got, claim, step, kill.Comm)

	return nil
}

func (a *auditValues) RecordSweepFailure(_ context.Context, claim, step, reason string) error {
	a.got = append(a.got, claim, step, reason)

	return nil
}

// TestMaskAuditChecksEachValue gives hostile values straight to the audit layer.
func TestMaskAuditChecksEachValue(t *testing.T) {
	t.Parallel()

	const token = "fake-token-0123"

	mask := NewLogMask()
	mask.add(token)

	cut := strings.Repeat("a", maxAuditText)

	for name, tc := range map[string]struct {
		claim, step, text string
		want              []string
	}{
		"valid":            {"job-1/plan", "step", "a reason", []string{"job-1/plan", "step", "a reason"}},
		"no step":          {"job-1/plan", "", "", []string{"job-1/plan", "", ""}},
		"token":            {token + "/plan", token, token, []string{"[masked]/plan", "[masked]", "[masked]"}},
		"unknown token":    {"dph_x/plan", "dph_x", "x", []string{notValidName, notValidName, "x"}},
		"line break":       {"job-1/pl\nan", "st\nep", "x", []string{notValidName, notValidName, "x"}},
		"no phase":         {"job-1", "step", "x", []string{notValidName, "step", "x"}},
		"long text":        {"job-1/plan", "step", cut + "b", []string{"job-1/plan", "step", cut + "..."}},
		"token at the cut": {"job-1/plan", "step", cut[5:] + token, []string{"job-1/plan", "step", cut[5:] + "[mask..."}},
		"rune at the cut":  {"job-1/plan", "step", cut[1:] + "é", []string{"job-1/plan", "step", cut[1:] + "..."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sink := &auditValues{got: nil}
			audit := &maskAudit{next: sink, mask: mask}

			err := errors.Join(
				audit.RecordStepRefusal(t.Context(), tc.claim, tc.step, tc.text),
				audit.RecordSweepKill(t.Context(), tc.claim, tc.step, SweepKill{PID: 1, Comm: tc.text}),
				audit.RecordSweepFailure(t.Context(), tc.claim, tc.step, tc.text),
			)
			if err != nil {
				t.Fatal(err)
			}

			if want := slices.Repeat(tc.want, 3); !slices.Equal(sink.got, want) {
				t.Errorf("records = %q, want %q", sink.got, want)
			}
		})
	}
}
