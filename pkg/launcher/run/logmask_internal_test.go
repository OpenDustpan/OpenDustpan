package run

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// errQuoted is an error that quotes a token.
var errQuoted = errors.New(`the server answered {"handoffToken":"fake-token-0123"}`)

// lazyToken is a value whose text comes from LogValue.
type lazyToken struct{}

func (lazyToken) LogValue() slog.Value { return slog.StringValue("fake-token-0123") }

// TestMaskHandlerMasksEachPlace gives a token to each place of a record.
func TestMaskHandlerMasksEachPlace(t *testing.T) {
	t.Parallel()

	const token = "fake-token-0123"

	for name, write := range map[string]func(log *slog.Logger){
		"message":        func(log *slog.Logger) { log.Info("refused " + token) },
		"error":          func(log *slog.Logger) { log.Info("refused", slog.Any("error", errQuoted)) },
		"text":           func(log *slog.Logger) { log.Info("refused", slog.String("text", token)) },
		"group":          func(log *slog.Logger) { log.Info("refused", slog.Group("g", slog.Any("error", errQuoted))) },
		"LogValuer":      func(log *slog.Logger) { log.Info("refused", slog.Any("value", lazyToken{})) },
		"With":           func(log *slog.Logger) { log.With(slog.Any("error", errQuoted)).Info("refused") },
		"after a group":  func(log *slog.Logger) { log.WithGroup("g").Info("refused", slog.Any("error", errQuoted)) },
		"list of values": func(log *slog.Logger) { log.Info("refused", slog.Any("list", []string{token})) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			secrets := &logSecrets{mu: sync.Mutex{}, tokens: nil}
			// An empty token must not change the text.
			secrets.add("")
			secrets.add(token)

			log := slog.New(&maskHandler{next: slog.NewJSONHandler(&out, nil), secrets: secrets})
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
