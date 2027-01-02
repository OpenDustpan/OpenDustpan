// Package stepoutput checks the source of a runner output.
package stepoutput

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Pulumi is the only tool that can declare a display from its step.
const Pulumi = "pulumi"

var stackName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}(/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}){2}$`)

// Preview matches the complete server command and the stack of the assignment.
func Preview(unit, namespace string, args []string) bool {
	stack, ok := strings.CutPrefix(unit, "pulumi:")
	return ok && strings.HasPrefix(stack, namespace+"/") && stackName.MatchString(stack) &&
		slices.Equal(
			args,
			[]string{
				"pulumi",
				"preview",
				"--non-interactive",
				"--stack=" + stack,
				"--json",
				"--show-sames",
				"--show-replacement-steps",
			},
		)
}

// Unsafe reports flags that disclose secrets or save an update plan.
func Unsafe(args []string) bool {
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		if flag == "--show-secrets" || flag == "--save-plan" {
			return true
		}
	}
	return false
}

// Structured reports a JSON invocation that must never use the log pipe.
func Structured(args []string) bool {
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		if flag == "--json" || flag == "-j" {
			return true
		}
	}
	return false
}

var errSource = errors.New("the output must have one source")

// CheckJSON checks presence before decoding. A null or empty field is still
// a second source. Older program outputs can have an empty path.
func CheckJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return errSource
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return errSource
		}
		for _, known := range []string{"standardOutput", "path", "args", "kind", "needed"} {
			if strings.EqualFold(name, known) && name != known {
				return errSource
			}
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return errSource
		}
		fields[name] = value
	}
	return checkSource(fields)
}

func checkSource(fields map[string]json.RawMessage) error {
	path, args, stdout := fields["path"], fields["args"], fields["standardOutput"]
	switch {
	case stdout != nil:
		if string(stdout) != "true" || path != nil || args != nil {
			return errSource
		}
	case args != nil:
		if (path != nil && string(path) != `""`) || args[0] != '[' || len(bytes.TrimSpace(args[1:len(args)-1])) == 0 {
			return errSource
		}
	default:
		if !fileSource(path) {
			return errSource
		}
	}
	return nil
}

func fileSource(path json.RawMessage) bool {
	return len(path) > 0 && path[0] == '"' && string(path) != `""`
}
