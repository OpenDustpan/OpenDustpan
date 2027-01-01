// Package pulumidiag extracts log messages from a captured Pulumi preview.
// It never returns parser errors. They can contain the text of the plan.
package pulumidiag

import (
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"
	"unicode"
)

const (
	maxMessage     = 64 << 10
	maxLog         = 1 << 20
	maxMembers     = 4096
	maxDepth       = 64
	maxToken       = 1 << 20
	maxSteps       = 100_000
	maxDiagnostics = 100_000
	cut            = "The launcher omitted part of the preview log.\n"
)

// Report contains only diagnostic lines. The caller must mask them before use.
// Failed includes errors after the log limit.
type Report struct {
	Lines  string
	Failed bool
}

type reader struct {
	dec               *jsontext.Decoder
	input             *io.LimitedReader
	lines             strings.Builder
	failed, truncated bool
}

// Read checks the preview envelope and every diagnostic before it releases
// any lines. A valid envelope alone does not authorize an upload.
func Read(src io.Reader) (Report, bool) {
	input := &io.LimitedReader{R: src, N: maxToken}
	r := reader{
		dec:       jsontext.NewDecoder(input),
		input:     input,
		lines:     strings.Builder{},
		failed:    false,
		truncated: false,
	}
	if !r.preview() {
		return Report{Lines: "", Failed: false}, false
	}
	if r.truncated {
		r.lines.WriteString(cut)
	}
	return Report{Lines: r.lines.String(), Failed: r.failed}, true
}

// next bounds the decoder buffer even for an unterminated string or number.
// Leave room for a delimiter. A token at an artificial EOF is never accepted.
func (r *reader) next() jsontext.Token {
	r.input.N = maxToken + 1 - int64(len(r.dec.UnreadBuffer()))
	before := r.dec.InputOffset()
	tok, err := r.dec.ReadToken()
	if err != nil || r.dec.StackDepth() > maxDepth || r.dec.InputOffset()-before > maxToken {
		return jsontext.Token{}
	}
	// The decoder keeps the member names of each open object to reject duplicates.
	if kind, n := r.dec.StackIndex(r.dec.StackDepth()); kind == '{' && n > 2*maxMembers {
		return jsontext.Token{}
	}
	return tok
}

func (r *reader) skip() bool {
	depth := r.dec.StackDepth()
	for {
		if r.next().Kind() == 0 {
			return false
		}
		if r.dec.StackDepth() <= depth {
			return true
		}
	}
}

func (r *reader) preview() bool {
	if r.next().Kind() != '{' {
		return false
	}
	steps := false
	for {
		key := r.next()
		if key.Kind() == '}' {
			break
		}
		if key.Kind() != '"' {
			return false
		}
		name := key.String()
		if !r.field(name) {
			return false
		}
		steps = steps || name == "steps"
	}
	_, err := r.dec.ReadToken()
	return steps && errors.Is(err, io.EOF) && r.input.N > 0
}

func (r *reader) field(name string) bool {
	switch name {
	case "steps":
		return r.list(maxSteps, r.step)
	case "diagnostics":
		return r.list(maxDiagnostics, r.diagnostic)
	case "maybeCorrupt":
		return r.next().Kind() == 'f'
	default:
		return r.skip()
	}
}

func (r *reader) list(limit int, item func() bool) bool {
	if r.next().Kind() != '[' {
		return false
	}
	for n := 0; ; n++ {
		kind := r.next().Kind()
		if kind == ']' {
			return true
		}
		if kind != '{' || n >= limit || !item() {
			return false
		}
	}
}

func (r *reader) step() bool {
	fields := map[string]string{"urn": "", "op": ""}
	return r.stringsOf(fields) && fields["op"] != "" && strings.HasPrefix(fields["urn"], "urn:pulumi:")
}

func (r *reader) diagnostic() bool {
	fields := map[string]string{"severity": "", "urn": "", "message": ""}
	return r.stringsOf(fields) && r.message(fields["severity"], fields["urn"], fields["message"])
}

// stringsOf reads only the named fields and checks the rest token by token.
func (r *reader) stringsOf(fields map[string]string) bool {
	for {
		key := r.next()
		if key.Kind() == '}' {
			return true
		}
		if key.Kind() != '"' {
			return false
		}
		name := key.String()
		if _, want := fields[name]; !want {
			if !r.skip() {
				return false
			}
			continue
		}
		value := r.next()
		if value.Kind() != '"' {
			return false
		}
		fields[name] = value.String()
	}
}

func unsafeRune(c rune) bool {
	return c != '\n' && c != '\t' && !unicode.IsPrint(c)
}

func (r *reader) message(severity, urn, msg string) bool {
	switch severity {
	case "error":
		r.failed = true
	case "warning", "info", "info#err", "debug":
	default:
		return false
	}
	if msg == "" || strings.IndexFunc(msg, unsafeRune) >= 0 ||
		strings.IndexFunc(urn, func(c rune) bool { return !unicode.IsPrint(c) }) >= 0 {
		return false
	}
	if urn != "" {
		msg = urn + ": " + msg
	}
	if !strings.HasSuffix(msg, "\n") {
		msg += "\n"
	}
	// Drop a whole line group at a bound. Cutting a secret before masking
	// would expose its prefix.
	if len(msg) > maxMessage || r.lines.Len()+len(msg) > maxLog-len(cut) {
		r.truncated = true
	} else if !r.truncated {
		r.lines.WriteString(msg)
	}
	return true
}
