package profile

import (
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// identifier is one name in a path under values: a letter, underscore or
// dollar sign, then letters, digits, underscores or dollar signs.
const identifier = `[\p{L}_$][\p{L}\p{Nd}_$]*`

var (
	valuesRef = regexp.MustCompile(
		`\bvalues((?:\.` + identifier + `|\[\s*"[^"\\]*"\s*\]|\[\s*'[^'\\]*'\s*\])*)`,
	)
	valuesWord  = regexp.MustCompile(`\bvalues\b`)
	plainKey    = regexp.MustCompile(`^[\w.\-]*$`)
	pathSegment = regexp.MustCompile(`\.(` + identifier + `)|\[\s*"([^"\\]*)"\s*\]|\[\s*'([^'\\]*)'\s*\]`)
)

// refsIn returns the paths under values that the expressions in n read. A
// computed index stops the path, so the path then names the whole subtree.
func refsIn(n *yaml.Node) [][]string {
	var out [][]string

	if n.Kind == yaml.ScalarNode {
		out = append(out, refsInText(n.Value)...)
	}

	for _, c := range n.Content {
		out = append(out, refsIn(c)...)
	}

	return out
}

// refsInText returns the paths under values that the expressions in text
// read. A scalar with an expression is scanned whole, because a "}" inside a
// string in the expression ends a match of "${...}" early. A scalar that
// reads $env may build the name of a key, so it reads the whole values tree. A
// quoted key that can hide a read does this too.
func refsInText(text string) [][]string {
	if !strings.Contains(text, "${") {
		return nil
	}

	out := pathsInText(text)

	hidden := slices.ContainsFunc(out, func(path []string) bool { return slices.ContainsFunc(path, hidesRead) })
	if hidden || strings.Contains(text, "$env") {
		out = append(out, []string{})
	}

	return out
}

// pathsInText returns the path of each reference into values in text.
func pathsInText(text string) [][]string {
	found := valuesRef.FindAllStringSubmatch(text, -1)
	out := make([][]string, 0, len(found))

	for _, m := range found {
		keys := pathSegment.FindAllStringSubmatch(m[1], -1)
		segs := make([]string, 0, len(keys))

		for _, s := range keys {
			segs = append(segs, s[1]+s[2]+s[3])
		}

		out = append(out, segs)
	}

	return out
}

// hidesRead reports whether a quoted key can hold a read of values that is not in
// quotes for the engine, as in "values['" + values.a + "']". The scan does not
// know where a string starts, so it takes the text between the two single quotes
// for a key. Such a text has the word values and the end of a string or a comment.
func hidesRead(key string) bool {
	return valuesWord.MatchString(key) && !plainKey.MatchString(key)
}
