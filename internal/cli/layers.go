package cli

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/pkg/audit"
)

// Source is the layer that gives a setting its value (ADR 63 decision 7).
type Source string

// The layers of the static configuration, in precedence order: a flag, then
// an environment variable, then the configuration file, then the built-in
// default (ADR 63 decision 1). The database layer comes in a later change.
const (
	SourceFlag    Source = "flag"
	SourceEnv     Source = "env"
	SourceFile    Source = "file"
	SourceDefault Source = "default"
)

// Log values of a sensitive setting: the log shows only whether it holds a
// value (ADR 63 decision 6).
const (
	valueSet    = "set"
	valueNotSet = "not set"
)

// LookupFunc answers the value of an environment variable, as os.LookupEnv.
type LookupFunc func(key string) (string, bool)

// Resolved is the effective value of one setting after the precedence, with
// the layers that hold a value, highest first. It gives its value only through
// Shown, which hides a value that no check of this process marked. A setting
// that is new and has no check is thus hidden, not shown. For a sensitive
// setting, no text of the value leaves Resolve.
//
// The fingerprint is an HMAC of the effective value under a random key of
// this process. It lets Changes see that a sensitive value changed without
// keeping the value. It never leaves the process: no log line and no audit
// entry holds it, and %v and %+v print no part of it.
type Resolved struct {
	Setting *Setting
	Source  Source
	// Layers are the sources that hold a value, highest first.
	Layers []Source
	// layersEqual reports that each layer holds the same value.
	layersEqual bool
	// value is the effective value, or nil for a sensitive setting. It is a
	// pointer, so fmt prints an address and not the text. empty reports that
	// the effective value has no text.
	value *string
	empty bool
	// checked reports that this process checked the value. Only MarkChecked,
	// MarkDeclared and KeepChecks set it.
	checked     bool
	fingerprint *fingerprintValue
}

// Shown answers the value for a log line, an audit entry and the settings API.
// It is the only way out of Resolved. A sensitive setting and a setting that
// holds a file path are set or not set. Any other value shows only after a
// check of this process marked it, and is set before that: it can be a secret
// in the wrong place. A default is a text of the declaration, so it always
// shows.
func (r *Resolved) Shown() string {
	presence := r.Setting.Sensitive || r.Setting.FilePath

	switch {
	case presence && r.empty:
		return valueNotSet
	case r.empty:
		return ""
	case presence, r.value == nil:
		return valueSet
	case r.checked, r.Source == SourceDefault:
		return *r.value
	default:
		return valueSet
	}
}

// Checked reports whether a check of this process marked the value.
func (r *Resolved) Checked() bool { return r.checked }

// MarkChecked marks the settings names in resolved as checked. A name is a flag,
// or the variable of a setting with no flag. A caller calls
// it after the check of the value, never before. components are the components
// that this process runs: a setting that none of them reads stays unmarked,
// because this process does not use it.
func MarkChecked(resolved []Resolved, components []string, names ...string) {
	for i := range resolved {
		r := &resolved[i]
		if namedBy(r.Setting, names) && readBy(r.Setting, components) {
			r.checked = true
		}
	}
}

// MarkDeclared marks each setting whose declaration is its check: a bool and a
// number, because Resolve holds only a value of that kind, and a free text. As
// for MarkChecked, a setting that no component reads stays unmarked.
func MarkDeclared(resolved []Resolved, components []string) {
	for i := range resolved {
		r := &resolved[i]
		if (r.Setting.Kind != KindString || r.Setting.FreeText != "") && readBy(r.Setting, components) {
			r.checked = true
		}
	}
}

// KeepChecks marks each setting in current whose value is the one that old holds
// with a mark: this process checked that value before.
func KeepChecks(old, current []Resolved) {
	for i := range current {
		r := &current[i]

		for j := range old {
			o := &old[j]
			if o.Setting == r.Setting && o.checked && sameFingerprint(o.fingerprint, r.fingerprint) {
				r.checked = true
			}
		}
	}
}

// namedBy reports whether names holds the flag of s, or its variable when it
// has no flag.
func namedBy(s *Setting, names []string) bool {
	if s.Flag == "" {
		return slices.Contains(names, s.Env)
	}

	return slices.Contains(names, s.Flag)
}

// readBy reports whether one of components reads s.
func readBy(s *Setting, components []string) bool {
	only, limited := componentOnly[s.Flag]

	return !limited || slices.Contains(components, only)
}

// fingerprintValue is an HMAC of a setting value under fingerprintKey. Its
// String and Format methods print nothing, and Resolved holds it behind a
// pointer, so fmt prints at most an address and never its bytes.
type fingerprintValue [sha256.Size]byte

// String answers "": a fingerprint never shows in text.
func (*fingerprintValue) String() string { return "" }

// Format prints nothing for every verb: a fingerprint never shows in text.
func (*fingerprintValue) Format(fmt.State, rune) {}

// sameFingerprint reports whether a and b hold the same fingerprint.
func sameFingerprint(a, b *fingerprintValue) bool {
	if a == nil || b == nil {
		return a == b
	}

	return *a == *b
}

// Layer is one layer that holds a value for a setting.
type Layer struct {
	Source Source
	Value  string
}

// Resolve applies the precedence flag > env > file > default to each
// setting (ADR 63 decision 1) and answers the result in the order of
// settings. It sets each flag in fs to its effective value, so the
// variables that fs binds hold the result. fs must be parsed. lookup reads
// the environment and file holds the decoded configuration file, nil when
// there is none.
//
// A variable that is empty or holds only whitespace is not set, for every
// type, so the next layer wins. The value of any other variable keeps the
// rules of Env, Setting.Bool and EnvInt: a bool is true for true or 1, and a bad
// int is -1, so the caller refuses it with the flag name.
func Resolve(fs *flag.FlagSet, settings []*Setting, lookup LookupFunc, file ConfigFile) ([]Resolved, error) {
	visited := map[string]bool{}

	fs.Visit(func(f *flag.Flag) { visited[f.Name] = true })

	out := make([]Resolved, 0, len(settings))

	for _, setting := range settings {
		// Defense in depth: Setting.Bool refuses the same value when the
		// command registers its flags. This check stays because Resolve reads
		// the variables with its own lookup, and it does not rely on that one.
		if err := checkEnvBool(setting, lookup); err != nil {
			return nil, err
		}

		layers := collectLayers(fs, setting, visited, lookup, file)

		winner := Layer{Source: SourceDefault, Value: setting.Default}
		if len(layers) > 0 {
			winner = layers[0]
		}

		if err := setting.CheckURL(winner.Source, winner.Value); err != nil {
			return nil, err
		}

		if err := applyWinner(fs, setting, winner); err != nil {
			return nil, err
		}

		out = append(
			out,
			newResolved(setting, winner, layers),
		)
	}

	return out, nil
}

// newResolved answers the result for setting. It keeps no text of a sensitive
// value and of a layer that lost. A sensitive setting and a setting that holds
// a file path do not compare their layers: the comparison must not show
// whether two secret values are equal.
func newResolved(setting *Setting, winner Layer, layers []Layer) Resolved {
	compare := !setting.Sensitive && !setting.FilePath

	out := Resolved{
		Setting: setting, Source: winner.Source, Layers: make([]Source, 0, len(layers)), layersEqual: compare,
		value: nil, empty: winner.Value == "", checked: false, fingerprint: fingerprint(winner.Value),
	}

	for _, layer := range layers {
		out.Layers = append(out.Layers, layer.Source)

		// The comparison uses the fingerprints: at a reload, a sensitive
		// variable is a token and not its value.
		if compare && !sameFingerprint(out.fingerprint, fingerprint(layer.Value)) {
			out.layersEqual = false
		}
	}

	if !setting.Sensitive {
		out.value = &winner.Value
	}

	return out
}

// applyWinner sets the flag of setting in fs to the value of winner, when
// the flag exists and the command line does not set it. A List flag gets
// the items of the value separated by white space, as its variable holds
// them, so a variable with two items does not become one item.
func applyWinner(fs *flag.FlagSet, setting *Setting, winner Layer) error {
	if setting.Flag == "" || winner.Source == SourceFlag {
		return nil
	}

	f := fs.Lookup(setting.Flag)
	if f == nil {
		return nil
	}

	if list, ok := f.Value.(*listValue); ok {
		list.setItems(strings.Fields(winner.Value))

		return nil
	}

	if err := fs.Set(setting.Flag, winner.Value); err != nil {
		return setting.Refuse(winner.Source, valueReason(f.Value), err)
	}

	return nil
}

// collectLayers answers the layers that hold a value for setting, highest
// first: the flag when the command line sets it, the variable when the
// environment has it, and the file key when the file has it.
func collectLayers(
	fs *flag.FlagSet, setting *Setting, visited map[string]bool, lookup LookupFunc, file ConfigFile,
) []Layer {
	var layers []Layer

	if f := fs.Lookup(setting.Flag); setting.Flag != "" && visited[setting.Flag] && f != nil {
		layers = append(layers, Layer{Source: SourceFlag, Value: f.Value.String()})
	}

	if raw, ok := lookupSet(lookup, setting.Env); setting.Env != "" && ok {
		layers = append(layers, Layer{Source: SourceEnv, Value: envValue(setting, raw)})
	}

	if value, ok := file[setting.File]; setting.File != "" && ok {
		layers = append(layers, Layer{Source: SourceFile, Value: value})
	}

	return layers
}

// fingerprintKey is the random HMAC key of this process. A fingerprint
// never leaves the process, and a new process makes a new key, so a
// fingerprint cannot be compared with a guess outside the process.
//
//nolint:gochecknoglobals // One key for the life of the process: each Resolve must use the same key.
var fingerprintKey = func() []byte {
	key := make([]byte, sha256.Size)
	_, _ = rand.Read(key) // crypto/rand.Read never fails: it panics.

	return key
}()

// fingerprintToken starts a value that SnapshotEnv put in place of a
// sensitive variable: the token holds the fingerprint of the value in hex,
// never the value. The NUL character cannot start a value from the
// environment, so no real value reads as a token.
const fingerprintToken = "\x00fingerprint:"

// fingerprint answers the HMAC of value under fingerprintKey. For a token of
// SnapshotEnv it answers the fingerprint that the token holds, so a reload
// against the snapshot sees the same fingerprint as the start against the
// real variable.
func fingerprint(value string) *fingerprintValue {
	var out fingerprintValue

	if hexText, ok := strings.CutPrefix(value, fingerprintToken); ok {
		if raw, err := hex.DecodeString(hexText); err == nil && len(raw) == len(out) {
			copy(out[:], raw)

			return &out
		}
	}

	mac := hmac.New(sha256.New, fingerprintKey)
	mac.Write([]byte(value))
	copy(out[:], mac.Sum(nil))

	return &out
}

// Changes answers the settings whose effective value differs between old and
// current, sorted by key, as audit changes with the old and the new value,
// the new layer and when the new value applies: TakesEffectNextStart, or
// empty for a value that applies at once. A sensitive setting shows only set
// or not set, also when its value changed from one secret to another. A
// setting that only one of the two lists holds is not a change.
func Changes(old, current []Resolved) []audit.Change {
	before := make(map[string]*Resolved, len(old))
	for i := range old {
		before[old[i].Setting.Name()] = &old[i]
	}

	var out []audit.Change

	effect := takesEffect()

	for i := range current {
		r := &current[i]

		prev, ok := before[r.Setting.Name()]
		if !ok || sameFingerprint(prev.fingerprint, r.fingerprint) {
			continue
		}

		// A setting that serve does not declare is read only at a start.
		when, known := effect[r.Setting.Name()]
		if !known {
			when = TakesEffectNextStart
		}

		oldValue := prev.Shown()
		out = append(out, audit.Change{
			Key: r.Setting.Name(), Old: &oldValue, New: r.Shown(), Layer: string(r.Source),
			TakesEffect: when,
		})
	}

	slices.SortFunc(out, func(a, b audit.Change) int { return strings.Compare(a.Key, b.Key) })

	return out
}

// LogChanges writes one INFO line for each changed setting with its key, its
// old value, its new value and its new layer (ADR 63 decision 9). The
// values of a sensitive setting are only set or not set.
func LogChanges(ctx context.Context, logger *slog.Logger, changes []audit.Change) {
	for _, change := range changes {
		when := change.TakesEffect
		if when == "" {
			when = "at once"
		}

		old := ""
		if change.Old != nil {
			old = *change.Old
		}

		logger.LogAttrs(ctx, slog.LevelInfo, "setting changed",
			slog.String("key", change.Key),
			slog.String("old", old),
			slog.String("value", change.New),
			slog.String("layer", change.Layer),
			slog.String("takes_effect", when),
		)
	}
}

// checkEnvBool refuses a value of a bool variable that strconv.ParseBool does
// not accept, as a flag value is refused. The check runs for every bool
// variable that is set, also when a flag or a lower layer has the final say,
// so a typo never stays hidden. The error names the variable and the values
// that it accepts, never the value: a wrong value can be a secret that was
// put in the wrong variable, and the value can hold CR, LF or a terminal
// escape.
func checkEnvBool(setting *Setting, lookup LookupFunc) error {
	if setting.Kind != KindBool {
		return nil
	}

	_, err := setting.envBool(lookup)

	return err
}

// envValue answers the raw value of a variable in the text form of the flag
// of setting, with the rules of Env, Setting.Bool and EnvInt.
func envValue(setting *Setting, raw string) string {
	if setting.Kind == KindBool {
		// Resolve refuses a value that is not a bool before it calls this, so
		// the error branch is a defense-in-depth layer: it answers false.
		value, err := parseEnvBool(raw)

		return strconv.FormatBool(err == nil && value)
	}

	if setting.Kind == KindInt {
		return strconv.FormatInt(parseEnvInt(raw, setting.Default), 10)
	}

	return raw
}

// lookupSet answers the value of the variable key, and false when it is
// unset, empty or holds only whitespace: such a variable is not a layer, so
// the next layer wins (the lead's review of ADR 63 part 1).
func lookupSet(lookup LookupFunc, key string) (string, bool) {
	value, ok := lookup(key)
	if !ok || strings.TrimSpace(value) == "" {
		return "", false
	}

	return value, true
}

// LayeredLookup answers a lookup that reads the environment first and then
// the configuration file. A variable that is empty or holds only whitespace
// is not set, so the file wins, for the variables that the server reads by name
// (for example DUSTPAN_ADMIN_TOKEN_FILE). A variable whose declaration has
// no file key reads only the environment.
func LayeredLookup(lookup LookupFunc, file ConfigFile) LookupFunc {
	return func(key string) (string, bool) {
		if value, ok := lookupSet(lookup, key); ok {
			return value, true
		}

		setting := ByEnv(key)
		if setting == nil || setting.File == "" {
			return "", false
		}

		value, ok := file[setting.File]

		return value, ok
	}
}

// LogResolved writes the configuration log of ADR 63 decisions 7 and 8:
// LogSettings, then LogOverrides.
func LogResolved(ctx context.Context, logger *slog.Logger, resolved []Resolved) {
	LogSettings(ctx, logger, resolved)
	LogOverrides(ctx, logger, resolved)
}

// LogSettings writes one INFO line for each setting with its key, its
// effective value and its layer. Shown hides a sensitive value and a value that
// this process did not check.
func LogSettings(ctx context.Context, logger *slog.Logger, resolved []Resolved) {
	for i := range resolved {
		r := &resolved[i]
		logger.LogAttrs(ctx, slog.LevelInfo, "setting",
			slog.String("key", r.Setting.Name()),
			slog.String("value", r.Shown()),
			slog.String("layer", string(r.Source)),
		)
	}
}

// LogOverrides writes one WARN line for each setting that more than one
// layer sets, also when the values are equal. The default is not a layer for
// this rule. The line names the winning layer and each layer that lost. The
// start checks only the value that applies, so a value that loses always
// shows as set: it can be a secret in the wrong place. For a setting whose
// value may show, the line says whether the values are equal. A sensitive
// setting and a setting that holds a file path show no comparison.
func LogOverrides(ctx context.Context, logger *slog.Logger, resolved []Resolved) {
	for i := range resolved {
		r := &resolved[i]
		if len(r.Layers) <= 1 {
			continue
		}

		overridden := make([]string, 0, len(r.Layers)-1)
		shown := []slog.Attr{slog.String(string(r.Source), r.Shown())}

		for _, layer := range r.Layers[1:] {
			overridden = append(overridden, string(layer))
			shown = append(shown, slog.String(string(layer), valueSet))
		}

		attrs := []slog.Attr{
			slog.String("key", r.Setting.Name()),
			slog.String("layer", string(r.Source)),
			slog.String("overridden", strings.Join(overridden, ",")),
		}

		if !r.Setting.Sensitive && !r.Setting.FilePath {
			values := "different"
			if r.layersEqual {
				values = "equal"
			}

			attrs = append(attrs, slog.String("values", values))
		}

		attrs = append(attrs, shown...)

		logger.LogAttrs(ctx, slog.LevelWarn, "setting has a value in more than one layer", attrs...)
	}
}

// SnapshotEnv answers a lookup over the values that lookup gives for keys
// now, for the reloads of the configuration file: a variable changes only at
// a restart, and the server clears the sensitive variables after the start
// reads them (see SensitiveEnvs). The snapshot keeps the value of a setting
// that is not sensitive. For a sensitive setting it keeps only a token with
// the fingerprint of the value, so the process never holds a secret for its
// whole life. The start resolves against the real variables; a reload
// resolves against the snapshot and sees the same fingerprints.
func SnapshotEnv(lookup LookupFunc, keys []string) LookupFunc {
	values := make(map[string]string, len(keys))

	for _, key := range keys {
		value, ok := lookup(key)
		if !ok {
			continue
		}

		if setting := ByEnv(key); setting != nil && setting.Sensitive && strings.TrimSpace(value) != "" {
			value = fingerprintToken + hex.EncodeToString(fingerprint(value)[:])
		}

		values[key] = value
	}

	return func(key string) (string, bool) {
		value, ok := values[key]

		return value, ok
	}
}
