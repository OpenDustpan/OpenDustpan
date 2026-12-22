package run

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// logSecrets holds the tokens that no record of the launcher log may hold: the
// handoff token, and the tokens of each step. It is safe for concurrent use.
type logSecrets struct {
	mu     sync.Mutex
	tokens []string
}

// add adds token. The log of a nil receiver has no mask, so add does nothing.
func (s *logSecrets) add(token string) {
	if s == nil || token == "" {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.tokens = append(s.tokens, token)
}

// addCredentials adds the job token and the git token of a step.
func (s *logSecrets) addCredentials(creds *protocol.CredentialsResponse) {
	s.add(creds.Token)

	if creds.Git != nil {
		s.add(creds.Git.Token)
	}
}

// mask returns text with launcher.MaskText in place of each token.
func (s *logSecrets) mask(text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, token := range s.tokens {
		text = strings.ReplaceAll(text, token, launcher.MaskText)
	}

	return text
}

// maskHandler is an slog.Handler that masks the tokens of secrets in each
// record before next gets it.
//
// Defense in depth: the errors of the session package hold no text of an
// answer. This layer does not rely on it, and covers each record of the
// launcher.
type maskHandler struct {
	next    slog.Handler
	secrets *logSecrets
}

var _ slog.Handler = (*maskHandler)(nil)

// Enabled implements slog.Handler.
func (h *maskHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle implements slog.Handler.
func (h *maskHandler) Handle(ctx context.Context, r slog.Record) error {
	masked := slog.NewRecord(r.Time, r.Level, h.secrets.mask(r.Message), r.PC)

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
	return &maskHandler{next: h.next.WithAttrs(h.attrs(attrs)), secrets: h.secrets}
}

// WithGroup implements slog.Handler.
func (h *maskHandler) WithGroup(name string) slog.Handler {
	return &maskHandler{next: h.next.WithGroup(name), secrets: h.secrets}
}

func (h *maskHandler) attrs(attrs []slog.Attr) []slog.Attr {
	masked := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		masked = append(masked, h.attr(a))
	}

	return masked
}

// attr masks the value of a. A value that is not text, for example an error,
// stays as it is when its text holds no token, and else becomes the masked text.
func (h *maskHandler) attr(a slog.Attr) slog.Attr {
	value := a.Value.Resolve()
	if value.Kind() == slog.KindGroup {
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(h.attrs(value.Group())...)}
	}

	text := value.String()
	if masked := h.secrets.mask(text); masked != text {
		return slog.String(a.Key, masked)
	}

	return slog.Attr{Key: a.Key, Value: value}
}
