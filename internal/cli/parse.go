package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// ErrFlagSyntax reports an argument that starts like a flag and has no flag
// name, for example ---database=<url>. The error does not show the argument.
const ErrFlagSyntax = ReasonError("an argument starts with - and has no valid flag name: write --<flag>=<value>")

// The refusals of a flag name. A name can hold a secret, for example when a
// person writes : in the place of =, so no text shows what the person wrote. It
// names a declared flag only.
const (
	// ErrFlagUnknown reports a flag that the command does not have.
	ErrFlagUnknown = ReasonError(
		"the command line has a flag that the command does not have: write --<flag>=<value>, " +
			"and run the command with -h for its flags",
	)
	// ErrFlagValue reports a flag with no value.
	ErrFlagValue = ReasonError("the flag needs a value")
)

// Parse parses args with fs, and no text that it writes or returns holds the
// value of a flag.
//
// The flag package puts a value that a bool or a number flag refuses in its
// error, and writes the error to the output of fs. Parse gives each flag a
// value that notes the refusal and does not return it, so the flag package
// never sees an error with a value. Parse then answers the Refusal of the
// first refused flag. The usage text goes to the output of fs as before. A
// flag set with no usage function prints only the name of its command: the
// flag package does not know the declared defaults of the flags.
func Parse(fs *flag.FlagSet, args []string) error {
	var refused *RefusalError

	guards := map[*flag.Flag]flag.Value{}

	fs.VisitAll(func(f *flag.Flag) {
		guards[f] = f.Value
		f.Value = &guardedValue{Value: f.Value, refuse: func(cause error) {
			if refused == nil {
				refused = flagSetting(f.Name).Refuse(SourceFlag, valueReason(guards[f]), cause)
			}
		}}
	})

	restore := func() {
		for f, value := range guards {
			f.Value = value
		}
	}
	defer restore()

	// The flag package writes each error to the output before the usage text.
	// The caller prints the error, so only the usage text goes to the output.
	out, usage := fs.Output(), fs.Usage

	defer func() { fs.SetOutput(out); fs.Usage = usage }()

	fs.SetOutput(io.Discard)
	fs.Usage = func() {
		restore()
		fs.SetOutput(out)

		if usage != nil {
			usage()
		} else {
			PrintUsage(flag.NewFlagSet(fs.Name(), flag.ContinueOnError), nil)
		}

		fs.SetOutput(io.Discard)
	}

	err := fs.Parse(args)
	if err == nil && refused != nil {
		return refused
	}

	// The flag package leaves an argument with a bad form in Args.
	if err != nil && !errors.Is(err, flag.ErrHelp) && fs.NArg() > 0 && badFlagForm(fs.Arg(0)) {
		return ErrFlagSyntax
	}

	if errors.Is(err, flag.ErrHelp) {
		return fmt.Errorf("read the command line: %w", err)
	}

	if err != nil {
		return flagNameError(fs, args)
	}

	return nil
}

// flagNameError answers the refusal of the argument where the flag package
// stopped. It does not use the error of the flag package, which shows the name:
// all the text before the first =.
func flagNameError(fs *flag.FlagSet, args []string) error {
	stopped := len(args) - fs.NArg() - 1
	if len(args) == 0 || stopped < 0 {
		return ErrFlagUnknown
	}

	name, _, _ := strings.Cut(strings.TrimLeft(args[stopped], "-"), "=")
	if fs.Lookup(name) != nil {
		return fmt.Errorf("--%s: %w", name, ErrFlagValue)
	}

	var names []string

	fs.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })

	return fmt.Errorf("%w%s", ErrFlagUnknown, DidYouMean(name, "--", names))
}

// guardedValue is a flag.Value that never returns the error of its value.
type guardedValue struct {
	flag.Value

	refuse func(cause error)
}

// Set implements flag.Value. It notes a refusal and answers nil.
func (g *guardedValue) Set(text string) error {
	if err := g.Value.Set(text); err != nil {
		g.refuse(err)
	}

	return nil
}

// IsBoolFlag reports whether the flag takes no value.
func (g *guardedValue) IsBoolFlag() bool { return isBoolFlag(g.Value) }

// isBoolFlag reports whether value is the value of a bool flag, as the flag
// package decides it.
func isBoolFlag(value flag.Value) bool {
	b, ok := value.(interface{ IsBoolFlag() bool })

	return ok && b.IsBoolFlag()
}

// valueReason answers the reason for a refused value of a flag of this type.
func valueReason(value flag.Value) ReasonError {
	if isBoolFlag(value) {
		return ErrBadBool
	}

	if getter, ok := value.(flag.Getter); ok {
		if _, isInt := getter.Get().(int64); isInt {
			return ErrBadInt
		}
	}

	return ErrBadValue
}

// flagSetting answers a setting that has only the name of a flag, for the
// refusal of a flag of any command. A command can have a flag with no
// declaration, or with the name of a setting of another command.
func flagSetting(name string) *Setting {
	return stringSetting(name, "", "", "", "")
}

// badFlagForm reports whether the flag package refuses the form of arg: it
// starts with one or two dashes, and then has no name.
func badFlagForm(arg string) bool {
	name, isFlag := strings.CutPrefix(arg, "-")
	if !isFlag || name == "" || name == "-" {
		return false
	}

	name = strings.TrimPrefix(name, "-")

	return strings.HasPrefix(name, "-") || strings.HasPrefix(name, "=")
}
