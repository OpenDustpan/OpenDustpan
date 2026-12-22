package profile

import (
	"regexp"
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
	pathSegment = regexp.MustCompile(`\.(` + identifier + `)|\[\s*"([^"\\]*)"\s*\]|\[\s*'([^'\\]*)'\s*\]`)
)

// readsOf answers the paths under values that one expression reads, as the method
// Reads of Evaluator does.
type readsOf = func(source string) ([][]string, error)

// readOnce returns reads with a memory: it parses each expression one time, also
// when many blocks read it.
func readOnce(reads readsOf) readsOf {
	type answer struct {
		paths [][]string
		err   error
	}

	known := map[string]answer{}

	return func(source string) ([][]string, error) {
		got, ok := known[source]
		if !ok {
			got.paths, got.err = reads(source)
			known[source] = got
		}

		return got.paths, got.err
	}
}

// refsIn returns the paths under values that the expressions in n read. A
// computed index stops the path, so the path then names the whole subtree. It
// skips each node in seen, and adds the nodes that it reads: many paths can lead to
// one node, and a document must not make this work grow.
func refsIn(n *yaml.Node, reads readsOf, seen map[*yaml.Node]bool) [][]string {
	if seen[n] {
		return nil
	}

	seen[n] = true

	var out [][]string

	if n.Kind == yaml.ScalarNode {
		out = append(out, refsInText(n.Value, reads)...)
	}

	for _, c := range n.Content {
		out = append(out, refsIn(c, reads, seen)...)
	}

	return out
}

// refsInText returns the paths under values that the expressions in text read. It
// splits the text as the open does. A text that does not split, or an expression
// that reads cannot follow, counts as a read of the whole values tree.
func refsInText(text string, reads readsOf) [][]string {
	if !strings.Contains(text, "${") {
		return nil
	}

	whole := [][]string{{}}

	spans, err := splitTemplate(text)
	if err != nil {
		return whole
	}

	var out [][]string

	for _, span := range spans {
		if !span.expr {
			continue
		}

		paths, err := reads(span.text)
		if err != nil {
			return whole
		}

		out = append(out, paths...)
	}

	return out
}

// pathsInText returns the path of each reference into values in text. Use it only
// for a text that soleValuesRef matches: a scan does not see each form of a read.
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
