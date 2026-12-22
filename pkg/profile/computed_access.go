package profile

import (
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	// AccessNone is the access of an expression that reads a secret for plans only
	// and a secret for applies only: no job can get it.
	AccessNone = "none"
	// AccessUnknown is the access of an expression that reads a value of an import.
	// A read of a revision resolves no import.
	AccessUnknown = "unknown"
)

// reach says which jobs can get a value. The zero value is no job, so a value whose
// reach nobody set goes to no job.
type reach struct {
	plan, apply bool
	// unknown reports a read of a value that the document does not hold.
	unknown bool
}

// everyJob is the reach of a value that is no secret, and of a secret with no
// $access.
func everyJob() reach { return reach{plan: true, apply: true, unknown: false} }

// reachOf returns the reach of a value whose entry has access.
func reachOf(access string) reach {
	return reach{plan: access != AccessWrite, apply: access != AccessRead, unknown: false}
}

// and returns the reach of a value that is made from a value of r and a value of o.
// Only this function joins two reaches, for an open and for a read of a revision.
func (r reach) and(o reach) reach {
	return reach{plan: r.plan && o.plan, apply: r.apply && o.apply, unknown: r.unknown || o.unknown}
}

// access returns the name of r. A secret of every job has the default access, and
// another value of every job has none.
func (r reach) access(secret bool) string {
	switch {
	case !r.plan && !r.apply:
		return AccessNone
	case r.unknown:
		return AccessUnknown
	case !r.apply:
		return AccessRead
	case !r.plan:
		return AccessWrite
	case secret:
		return AccessDefault
	default:
		return ""
	}
}

// computedAccess returns the access of each value of an expression, by its path. It
// computes no expression: it follows the reads, in the order of the open.
func (d *Document) computedAccess(reads readsOf) map[string]string {
	in := accessReader{doc: d, order: d.leafOrder(), known: map[*yaml.Node]marked{}, imports: len(importsOf(d)) > 0}
	reads = readOnce(reads)
	out := map[string]string{}

	for _, l := range d.leaves {
		if _, ok := l.expression(); !ok {
			in.known[l.node] = marked{reach: reachOf(l.entry.Access), secret: l.entry.Secret}
		}
	}

	for i, l := range d.leaves {
		text, ok := l.expression()
		if !ok {
			continue
		}

		got := marked{reach: everyJob(), secret: false}

		for _, p := range refsInText(text, reads) {
			got = got.and(in.read(p, i))
		}

		in.known[l.node] = got
		out[l.entry.Path] = got.reach.access(got.secret)
	}

	return out
}

// marked is the reach of a value and its secret mark.
type marked struct {
	reach  reach
	secret bool
}

func (m marked) and(o marked) marked {
	return marked{reach: m.reach.and(o.reach), secret: m.secret || o.secret}
}

// accessReader holds what computedAccess knows about the nodes of a document.
type accessReader struct {
	doc     *Document
	order   leafOrder
	imports bool
	known   map[*yaml.Node]marked
}

// read returns the reach of the value at p for the expression at the position at.
func (in *accessReader) read(p []string, at int) marked {
	n, _ := in.doc.resolve(p)
	if n == nil || in.order.latest(n) >= at {
		// The value comes from an import, or an open fails.
		return marked{reach: reach{plan: true, apply: true, unknown: true}, secret: false}
	}

	return in.under(n)
}

// under returns the reach of all the values at or under n.
func (in *accessReader) under(n *yaml.Node) marked {
	if got, ok := in.known[n]; ok {
		return got
	}

	// An import can add values to a map.
	got := marked{reach: reach{plan: true, apply: true, unknown: in.imports}, secret: false}

	for i := 1; i < len(n.Content); i += pairSize {
		got = got.and(in.under(n.Content[i]))
	}

	in.known[n] = got

	return got
}

// expression returns the text of l when an open computes it.
func (l *leafNode) expression() (string, bool) {
	text, ok := l.entry.Value.(string)

	return text, ok && strings.Contains(text, "${")
}

// leafOrder is the order in which an open computes the expressions of a document.
type leafOrder struct {
	// at is the position of each expression, and last the latest position at or
	// under a node.
	at, last map[*yaml.Node]int
}

func (d *Document) leafOrder() leafOrder {
	o := leafOrder{at: map[*yaml.Node]int{}, last: map[*yaml.Node]int{}}

	for i, l := range d.leaves {
		if _, ok := l.expression(); ok {
			o.at[l.node] = i
		}
	}

	return o
}

// latest returns the last position of an expression at or under n.
func (o leafOrder) latest(n *yaml.Node) int {
	if at, ok := o.last[n]; ok {
		return at
	}

	out := notInOrder
	if at, ok := o.at[n]; ok {
		out = at
	}

	if n.Kind == yaml.MappingNode && !isEntryMap(n) {
		for i := 1; i < len(n.Content); i += pairSize {
			out = max(out, o.latest(n.Content[i]))
		}
	}

	o.last[n] = out

	return out
}
