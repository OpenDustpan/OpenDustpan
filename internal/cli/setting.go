package cli

import (
	"flag"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

// The text forms of a bool value.
const (
	valueTrue  = "true"
	valueFalse = "false"
)

// Kind is the value type of a setting: it selects the flag constructor and
// the environment parser of the declaration.
type Kind int

const (
	// KindString reads a string flag or variable.
	KindString Kind = iota
	// KindBool reads a bool flag or variable: true when the trimmed value is
	// true or 1, else false.
	KindBool
	// KindInt reads an int64 flag or variable in decimal. An invalid value
	// answers -1, so the caller rejects it with the flag names.
	KindInt
)

// Setting declares one setting once: the flag name (empty when the setting
// has no flag), the environment variable (empty when the setting has no
// variable), the default as a decimal or plain string, the --help text and
// the reference row. The same declaration registers the flag, prints --help
// and generates docs/reference/configuration.md, so the three never drift.
//
// File is the key of the setting in the configuration file (ADR 63), empty
// when the file cannot set it. Sensitive marks a setting that can hold a
// credential: a secret or the database URL. A log line shows a sensitive
// setting only as set or not set, never its value, a part of it or a hash of
// it (ADR 63 decision 6). URL marks a setting that holds a URL and is not
// sensitive: CheckURL refuses a value with user information, so its value
// can go in a log line.
type Setting struct {
	Flag      string
	Env       string
	Default   string
	Help      string
	Reference string
	Doc       string
	File      string
	Kind      Kind
	Sensitive bool
	URL       bool
	// StaticCredentialHost marks a setting that names a host to which the
	// server sends a static credential: a password, a key or a token that
	// the static layer holds. Such a setting is static only, and its
	// declaration refuses a database layer.
	StaticCredentialHost bool
	// StepInput marks a variable that the launcher sets for the process of a
	// step. The server does not read it, so it has no flag and no file key.
	StepInput bool
	// NoPasswordInFile refuses a URL with a password in the configuration
	// file and in the flag: a flag shows in a process list, so a secret
	// comes from a variable or a *_FILE key only.
	NoPasswordInFile bool
	// FreeText says why the setting accepts every text, for example a name for
	// people. No check can refuse a value of it, so the declaration is the
	// decision that the log can show it. Empty means that the setting needs a
	// check: without one, the log shows only that it is set.
	FreeText string
	// UnknownForm says why the start accepts a value that it cannot recognize.
	// The log shows such a value as set. A check can still mark a value of a
	// known form. Empty means that the start refuses each value that it does not
	// recognize.
	UnknownForm string
	// ReducesSecurity marks a bool setting whose value true weakens a
	// default guard. The settings resource shows it with mayReduceSecurity.
	ReducesSecurity bool
	// FilePath marks a setting that holds a path of a file or directory. The
	// start log, the start entry and the settings API show it only as set or
	// not set: a path can hold a secret in the wrong place, and it names a
	// location on the host. It is not Sensitive: the server does not clear
	// it from the environment.
	FilePath bool
}

// ByFlag answers the declaration of the flag name. It panics when the flag
// has no declaration: every flag in the table must come from here, and the
// tests register every flag, so a typo fails fast.
func ByFlag(name string) *Setting {
	for _, s := range Settings {
		if s.Flag == name {
			return s
		}
	}

	panic(fmt.Sprintf("cli: flag --%s has no setting declaration", name))
}

// ByEnv answers the declaration of the environment variable, or nil when no
// declaration names it.
func ByEnv(name string) *Setting {
	for _, s := range Settings {
		if s.Env == name {
			return s
		}
	}

	return nil
}

// WithDoc sets the reference description of a setting with a flag and
// answers it, so the secrets section describes flagged settings without a
// second declaration.
func (s *Setting) WithDoc(doc string) *Setting {
	s.Doc = doc

	return s
}

// WithFile sets the configuration file key of a setting and answers it.
func (s *Setting) WithFile(key string) *Setting {
	s.File = key

	return s
}

// WithURL marks a setting as a URL that refuses user information and
// answers it.
func (s *Setting) WithURL() *Setting {
	s.URL = true

	return s
}

// WithFreeText declares that a setting accepts every text, with the reason, and
// answers it.
func (s *Setting) WithFreeText(reason string) *Setting {
	s.FreeText = reason

	return s
}

// WithUnknownForm declares that the start accepts a value that it cannot
// recognize and shows it as set, with the reason, and answers the setting.
func (s *Setting) WithUnknownForm(reason string) *Setting {
	s.UnknownForm = reason

	return s
}

// CheckServer refuses a server URL that a client command cannot use: a value
// that CheckURL refuses, another scheme than http and https, and a URL with no
// host. The commands show an accepted server URL in later errors, so the check
// comes before the first request.
func CheckServer(source Source, server string) error {
	setting := ByFlag("server")

	if err := setting.CheckURL(source, server); err != nil {
		return err
	}

	parsed, err := url.Parse(server)
	if err != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return setting.Refuse(source, ErrServerURL, nil)
	}

	return nil
}

// CheckURL answers an error when s is a URL setting and the value from source
// is not a URL, has user information, or has a query or a fragment. Each of
// these parts can hold a credential, and a value that passes goes in log
// lines. The error is a Refusal. An empty value and a setting that is not a
// URL setting pass.
func (s *Setting) CheckURL(source Source, value string) error {
	if !s.URL || strings.TrimSpace(value) == "" {
		return nil
	}

	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return s.Refuse(source, ErrURLInvalid, nil)
	}

	if parsed.User != nil {
		return s.Refuse(source, ErrURLUserInfo, nil)
	}

	// A dir:<path> value has no host. A ? or a # is part of the path there.
	if parsed.Scheme != "dir" && strings.ContainsAny(value, "?#") {
		return s.Refuse(source, ErrURLQuery, nil)
	}

	return nil
}

// WithNoPasswordInFile refuses a URL with a password for the setting in the
// configuration file and in the flag and answers it.
func (s *Setting) WithNoPasswordInFile() *Setting {
	s.NoPasswordInFile = true

	return s
}

// WithReducesSecurity marks a bool setting whose value true weakens a
// default guard, and answers it.
func (s *Setting) WithReducesSecurity() *Setting {
	s.ReducesSecurity = true

	return s
}

// WithStepInput marks a variable that the launcher sets for the process of a
// step, and answers it. Such a variable holds no credential. A test checks this:
// the variable name and its description must not match the credential rules.
func (s *Setting) WithStepInput() *Setting {
	s.StepInput = true

	return s
}

// WithSensitive marks a setting as sensitive and answers it.
func (s *Setting) WithSensitive() *Setting {
	s.Sensitive = true

	return s
}

// WithFilePath marks a setting as one that holds a file path, and answers it.
func (s *Setting) WithFilePath() *Setting {
	s.FilePath = true

	return s
}

// WithStaticCredentialHost marks a setting as one that names a host to which
// the server sends a static credential, and answers it. Such a setting is
// static only: its declaration refuses a database layer.
func (s *Setting) WithStaticCredentialHost() *Setting {
	s.StaticCredentialHost = true

	return s
}

// Name answers the name that logs and errors use for the setting: the file
// key, else the flag name, else the environment variable.
func (s *Setting) Name() string {
	switch {
	case s.File != "":
		return s.File
	case s.Flag != "":
		return s.Flag
	default:
		return s.Env
	}
}

// ByFile answers the declaration of the configuration file key, or nil when
// no declaration names it.
func ByFile(key string) *Setting {
	for _, s := range Settings {
		if s.File != "" && s.File == key {
			return s
		}
	}

	return nil
}

// PrintDefaults prints the flags of fs with the defaults that settings declare.
// A command passes its own declarations: serve and dev declare the listen
// address with different defaults.
//
// Defense in depth: no registration of a declaration gives the value of a
// variable to the flag package. This function stays, and does not rely on the
// registration, so that a flag that is registered in another way does not show
// the value of its variable.
func PrintDefaults(fs *flag.FlagSet, settings []*Setting) {
	for _, s := range settings {
		if f := fs.Lookup(s.Flag); f != nil {
			f.DefValue = s.Default
		}
	}

	fs.PrintDefaults()
}

// PrintUsage prints the name of the command and then its flags with
// PrintDefaults. A failed write has no caller to tell, so it ends the text.
func PrintUsage(fs *flag.FlagSet, settings []*Setting) {
	if _, err := fmt.Fprintf(fs.Output(), "Usage of %s:\n", fs.Name()); err != nil {
		return
	}

	PrintDefaults(fs, settings)
}

// String registers the declaration as a string flag with its environment
// default and help.
func (s *Setting) String(fs *flag.FlagSet, target *string) {
	fs.StringVar(target, s.Flag, s.Default, s.Help)
	*target = Env(s.Env, s.Default)
}

// StringWith is String with a lookup for the variable.
//
// The flag package gets the declared default only, and the target then gets the
// value of the variable. So no usage text can show that value, which can hold a
// password. List, Bool and Int64 do the same.
func (s *Setting) StringWith(fs *flag.FlagSet, target *string, lookup LookupFunc) {
	fs.StringVar(target, s.Flag, s.Default, s.Help)
	*target = EnvWith(lookup, s.Env, s.Default)
}

// List registers the declaration as a repeatable string flag: each
// occurrence adds one item, and no item is split. The environment variable
// holds the items separated by white space, so an item can hold a comma.
// The first flag occurrence replaces the items of the variable.
func (s *Setting) List(fs *flag.FlagSet, target *[]string) {
	*target = strings.Fields(s.Default)
	fs.Var(&listValue{items: target, set: false}, s.Flag, s.Help)
	*target = strings.Fields(Env(s.Env, s.Default))
}

// listValue is the flag.Value of a List flag.
type listValue struct {
	items *[]string
	set   bool
}

// String implements flag.Value.
func (v *listValue) String() string {
	if v == nil || v.items == nil {
		return ""
	}

	return strings.Join(*v.items, " ")
}

// Set implements flag.Value: the first call replaces the items of the
// environment, later calls add one item each.
func (v *listValue) Set(item string) error {
	if !v.set {
		*v.items = nil
		v.set = true
	}

	*v.items = append(*v.items, item)

	return nil
}

// setItems replaces the items with items. It is not an occurrence of the
// flag, so the first occurrence after it still replaces the items.
func (v *listValue) setItems(items []string) {
	if v.items != nil {
		*v.items = items
	}
}

// Bool registers the declaration as a bool flag with its environment
// default and help. A variable that holds a value that is not a bool returns
// an error that wraps ErrBadBool and names the variable. The flag is
// registered also then, so the caller can show the usage, but the caller
// must stop: the command does not run with a value that it refused.
func (s *Setting) Bool(fs *flag.FlagSet, target *bool) error {
	value, err := s.envBool(os.LookupEnv)
	fs.BoolVar(target, s.Flag, false, s.Help)
	*target = value

	return err
}

// Int64 registers the declaration as an int64 flag with its environment
// default and help. An invalid variable answers -1, so the caller rejects
// it with the flag names.
func (s *Setting) Int64(fs *flag.FlagSet, target *int64) {
	fs.Int64Var(target, s.Flag, mustParseInt(s.Default), s.Help)
	*target = EnvInt(s.Env, s.Default)
}

// Env answers the string variable key, or fallback when it is unset.
func Env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}

	return fallback
}

// envBool answers the value of the bool variable of the declaration with
// lookup: false when the declaration has no variable, or when the variable is
// unset, empty or holds only whitespace. A value that strconv.ParseBool does
// not accept returns an error that wraps ErrBadBool. The error names the
// variable and the values that it accepts, never the value: a wrong value
// can be a secret that was put in the wrong variable, and the value can hold
// CR, LF or a terminal escape.
func (s *Setting) envBool(lookup LookupFunc) (bool, error) {
	if s.Env == "" {
		return false, nil
	}

	raw, ok := lookupSet(lookup, s.Env)
	if !ok {
		return false, nil
	}

	value, err := parseEnvBool(raw)
	if err != nil {
		return false, s.Refuse(SourceEnv, ErrBadBool, err)
	}

	return value, nil
}

// parseEnvBool answers the value of a bool variable: the result of
// strconv.ParseBool on the trimmed, lower-case value, as for a flag value. A
// value that ParseBool does not accept returns ErrBadBool.
func parseEnvBool(raw string) (bool, error) {
	value, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(raw)))
	if err != nil {
		return false, ErrBadBool
	}

	return value, nil
}

// EnvInt answers the int64 variable key in decimal, or def when it is unset
// or blank. An invalid or negative value answers -1, so the caller rejects
// it with the flag names. Zero means the domain default, so only negative
// values fail.
func EnvInt(key, def string) int64 {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return mustParseInt(def)
	}

	return parseEnvInt(raw, def)
}

// parseEnvInt answers the value of an int64 variable in decimal, def when it
// is blank, or -1 when it is invalid or negative.
func parseEnvInt(raw, def string) int64 {
	if strings.TrimSpace(raw) == "" {
		return mustParseInt(def)
	}

	parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || parsed < 0 {
		return -1
	}

	return parsed
}

// mustParseInt parses the fixed default of an int64 declaration. The
// defaults are constants in this file, so a bad one is a programmer error.
func mustParseInt(raw string) int64 {
	parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		panic(fmt.Sprintf("cli: bad int default %q: %v", raw, err))
	}

	return parsed
}

// DeclaredEnvs answers the sorted environment names of every declaration
// that names one.
func DeclaredEnvs() []string {
	var envs []string

	for _, s := range Settings {
		if s.Env != "" {
			envs = append(envs, s.Env)
		}
	}

	slices.Sort(envs)

	return envs
}

// SensitiveEnvs answers, in order, the environment variables of the settings
// that can hold a secret. The server clears each of them after the start
// reads it.
func SensitiveEnvs() []string {
	var envs []string

	for _, s := range Settings {
		if s.Env != "" && s.Sensitive {
			envs = append(envs, s.Env)
		}
	}

	slices.Sort(envs)

	return slices.Compact(envs)
}

// ExternalSecretEnvs answers the environment variables that can hold a secret
// and that no Setting declares: a library or an adapter reads each of them
// directly. The S3 adapter reads the first three when it opens a blob store.
// The Postgres driver reads the last two when it parses the database URL. Only
// the compare command of the nightly performance run reads GITHUB_TOKEN; serve
// clears it too, so that a server that starts in a workflow does not keep it.
// The server clears each of them with the variables of SensitiveEnvs, after
// the start has read them.
//
// HTTP_PROXY, HTTPS_PROXY and ALL_PROXY may carry a password, but they are not
// in this list. The Go HTTP client reads them once, at its first outbound
// request. That request can come before the clear (with an S3 blob store, the
// probe writes come first) or after it (without S3). In the second case the
// clear would make each later outbound request skip the proxy. The operator
// must keep a proxy password out of the environment of serve.
func ExternalSecretEnvs() []string {
	return []string{
		"AWS_ACCESS_KEY_ID",
		"AWS_SECRET_ACCESS_KEY",
		"AWS_SESSION_TOKEN",
		"GITHUB_TOKEN",
		"PGPASSWORD",
		"PGSSLPASSWORD",
	}
}

// SettingsFor answers the declarations of the flag names in order. It
// panics when a flag has no declaration, as ByFlag does.
func SettingsFor(flags ...string) []*Setting {
	out := make([]*Setting, 0, len(flags))

	for _, name := range flags {
		out = append(out, ByFlag(name))
	}

	return out
}
