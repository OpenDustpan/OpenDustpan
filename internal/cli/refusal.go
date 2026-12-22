package cli

import (
	"errors"
	"flag"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Reason says why a value of a setting is refused and what to set instead.
//
// A reason is a constant of the program. An untyped constant converts to it,
// and a value that comes from outside does not, so a call site cannot put the
// refused value or the text of another error in it by accident. It is an error
// too, so errors.Is finds the reason of a refusal.
type Reason string

// Error answers the text of the reason.
func (r Reason) Error() string { return string(r) }

// The reasons that settings of different commands share.
const (
	// ErrURLUserInfo is a URL setting whose value has user information.
	ErrURLUserInfo = Reason("the URL has user information. Remove the user name and the password from the URL")
	// ErrURLInvalid is a URL setting whose value is not a URL.
	ErrURLInvalid = Reason("the value is not a URL")
	// ErrURLQuery is a URL setting whose value has a query or a fragment.
	ErrURLQuery = Reason("the URL has a query or a fragment. Remove the text from the first ? or # on")
	// ErrFileRead is a setting that names a file that the program cannot read.
	ErrFileRead = Reason("set the path of a file that the program can read")
	// ErrFileMode is a setting that names a secret file that other users can
	// access.
	ErrFileMode = Reason("the file allows group or other access. Run chmod 600 on the file")
	// ErrFileNoToken is a token file with no token in it.
	ErrFileNoToken = Reason("the file holds no token")
	// ErrBadBool is a bool setting with a value that is not accepted.
	ErrBadBool = Reason("not a bool value: set true, false, 1 or 0")
	// ErrBadInt is a number setting with a value that is not a number.
	ErrBadInt = Reason("set a decimal integer")
	// ErrBadValue is a flag that refuses its value for another reason.
	ErrBadValue = Reason("the flag does not accept the value")
	// ErrListenForm is a listen address that is not <host>:<port>.
	ErrListenForm = Reason("set host:port or :port, for example :8080")
	// ErrListenPort is a listen address with a port above 65535.
	ErrListenPort = Reason("the port must be a number from 0 to 65535, for example :8080")
	// ErrServerURL is a server URL that a client command cannot use.
	ErrServerURL = Reason("set the base URL of the server: http:// or https:// with a host, for example https://dustpan.example")
)

// The reasons of the client commands.
const (
	errCAFileEmpty = Reason("the file has no PEM certificate")
	errToolCode    = Reason("use pulumi or opentofu")
	errUnitPattern = Reason("use letters, digits, '-', '_', '.' and '*', and no two '*' next to each other")
	errCollection  = Reason("use the ID or the name of a collection, as opendustpan collection list prints it")
	errNamespace   = Reason("use the name of a namespace")
	errRelease     = Reason("use the kind, the name and the system of a release, as opendustpan registry list prints them")
	errVersion     = Reason("use a semantic version, for example 1.2.3")
	errKeyExists   = Reason("a file exists at this path. Set the path of a new file")
	errKeyWrite    = Reason("the program cannot make the file. Set a path in a directory that it can write to")
)

// Refusal is the error of a refused setting. Its text names the setting, the
// source of the value and the reason. It never holds the value, a part of it
// or the text of the cause, because each setting can hold a secret that was
// put in the wrong place. The rule has no list of secret settings, so no
// setting can be missing from one.
type Refusal struct {
	setting *Setting
	source  Source
	reason  Reason
	cause   error
	item    int
}

// Refuse answers the refusal of the value that source gives to s. cause is the
// error that the check returned, or nil. errors.Is finds the reason and the
// cause. The text shows of the cause only the error number of the operating
// system, for example "no such file or directory".
func (s *Setting) Refuse(source Source, reason Reason, cause error) *Refusal {
	return &Refusal{setting: s, source: source, reason: reason, cause: cause, item: 0}
}

// Item names the position of the refused item, from 1, for a setting that
// holds a list. It answers r.
func (r *Refusal) Item(position int) *Refusal {
	r.item = position

	return r
}

// Setting answers the setting that is refused.
func (r *Refusal) Setting() *Setting { return r.setting }

// Error answers the text of the refusal.
func (r *Refusal) Error() string {
	var text strings.Builder

	text.WriteString("invalid " + r.setting.Label())

	switch r.source {
	case SourceFlag:
		text.WriteString(", set by the flag")
	case SourceEnv:
		text.WriteString(", set by the variable")
	case SourceFile:
		text.WriteString(", set by the key " + r.setting.File + " of the configuration file")
	case SourceDefault:
	}

	text.WriteString(": ")

	if r.item > 0 {
		text.WriteString("item " + strconv.Itoa(r.item) + ": ")
	}

	text.WriteString(string(r.reason))

	if number, ok := errors.AsType[syscall.Errno](r.cause); ok {
		text.WriteString(" (" + number.Error() + ")")
	}

	return text.String()
}

// Unwrap answers the reason and the cause, for errors.Is and errors.As.
func (r *Refusal) Unwrap() []error {
	if r.cause == nil {
		return []error{r.reason}
	}

	return []error{r.reason, r.cause}
}

// Label answers the names of the setting for an error: the flag with its
// variable, or the variable of a setting that has no flag.
func (s *Setting) Label() string {
	switch {
	case s.Flag == "":
		return s.Env
	case s.Env == "":
		return "--" + s.Flag
	default:
		return "--" + s.Flag + " (" + s.Env + ")"
	}
}

// SourceIn answers the source of the setting for a command that reads only
// flags and variables: the flag when the command line sets it, the variable
// when the environment has it, else the default. After Resolve, use SourceOf:
// Resolve sets each flag, so each one then looks like a flag of the command
// line.
func (s *Setting) SourceIn(fs *flag.FlagSet) Source {
	visited := false

	fs.Visit(func(f *flag.Flag) { visited = visited || f.Name == s.Flag })

	if visited {
		return SourceFlag
	}

	if s.Env != "" {
		if _, ok := os.LookupEnv(s.Env); ok {
			return SourceEnv
		}
	}

	return SourceDefault
}

// SourceOf answers the source of the setting name in resolved.
func SourceOf(resolved []Resolved, name string) Source {
	for _, r := range resolved {
		if name != "" && (r.Setting.Flag == name || r.Setting.Env == name) {
			return r.Source
		}
	}

	return SourceDefault
}

// errorTree is an error that holds more than one error.
type errorTree interface {
	error
	Unwrap() []error
}

// NameSource gives each Refusal in err that has no source the source that
// sourceOf answers for its setting, and answers err. A check that gets only a
// value makes a refusal with no source, and the command that knows the
// sources adds them here, in one place.
func NameSource(err error, sourceOf func(s *Setting) Source) error {
	if refusal, ok := errors.AsType[*Refusal](err); ok && refusal.source == SourceDefault {
		refusal.source = sourceOf(refusal.setting)
	}

	// AsType answers only the first refusal, and a joined error can hold more.
	if tree, ok := errors.AsType[errorTree](err); ok {
		for _, part := range tree.Unwrap() {
			_ = NameSource(part, sourceOf)
		}
	}

	return err
}
