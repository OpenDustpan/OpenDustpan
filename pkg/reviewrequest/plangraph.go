package reviewrequest

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// The errors of NewPlanGraph. An adapter translates them, or treats them as a
// conflict.
var (
	// ErrPlanEmpty reports a plan with no operation.
	ErrPlanEmpty = errors.New("reviewrequest: plan graph has no operation")
	// ErrPlanAddress reports an address that is not an OpenTofu address, or
	// that holds a hidden character.
	ErrPlanAddress = errors.New("reviewrequest: plan graph address is not valid")
	// ErrPlanDuplicate reports two operations on one address.
	ErrPlanDuplicate = errors.New("reviewrequest: plan graph names one operation twice")
	// ErrPlanOperation reports an operation kind that the checker does not
	// know.
	ErrPlanOperation = errors.New("reviewrequest: plan graph operation kind is not known")
	// ErrPlanEdge reports an edge that a dependency graph cannot hold: a
	// self edge, or a cycle.
	ErrPlanEdge = errors.New("reviewrequest: plan graph edge is not valid")
)

// The reasons of a conflict result. Each reason is a fixed wire value.
const (
	// ReasonClosureReachesOtherPlan reports a replacement whose closure
	// reaches the other plan.
	ReasonClosureReachesOtherPlan = "closure-reaches-other-plan"
	// ReasonClosureNotInWriteSet reports a reader of a replaced instance that
	// the plan of the replacement does not change.
	ReasonClosureNotInWriteSet = "closure-not-in-write-set"
	// ReasonClosureUnproven reports a plan whose closure the checker cannot
	// prove.
	ReasonClosureUnproven = "closure-unproven"
)

const (
	// maxPlanAddressLength bounds one address of a plan, in bytes.
	maxPlanAddressLength = 512
	// maxClosureNodes bounds the nodes of one downstream closure.
	maxClosureNodes = 50_000
	// maxClosureEdges bounds the edges that one downstream closure visits.
	maxClosureEdges = 200_000
	// planPathSegments is the initial capacity of a split path.
	planPathSegments = 4
)

// Edge is one dependency edge of a plan: From reads To, directly or through a
// depends_on or the dependencies of the state. The downstream closure of To
// names From.
type Edge struct {
	From string
	To   string
}

// PlanGraph is the operations, the read set and the dependency edges of one
// plan. It computes the downstream closure of each replaced address itself.
// The zero value is not provable: only NewPlanGraph makes a graph that can be
// proved.
type PlanGraph struct {
	ops        []Operation
	writes     map[string]OperationKind
	reads      map[string]struct{}
	edges      []Edge
	dependents map[string][]string
	unresolved map[string]struct{}
	closures   map[string][]string
	touched    map[string][]string
	provable   bool
}

// NewPlanGraph returns the graph of one plan. It refuses an empty plan, an
// address that is not an OpenTofu address, a duplicate operation, and an edge
// that cannot belong to a dependency graph. It marks the graph not provable
// when an expression is unresolved, an address is a data source or a provider
// configuration, or a downstream closure reaches its node or edge limit.
func NewPlanGraph(ops []Operation, reads []string, edges []Edge, unresolved []string) (PlanGraph, error) {
	if len(ops) == 0 {
		return PlanGraph{}, ErrPlanEmpty
	}

	g := PlanGraph{
		ops:        slices.Clone(ops),
		writes:     make(map[string]OperationKind, len(ops)),
		reads:      make(map[string]struct{}, len(reads)),
		edges:      make([]Edge, 0, len(edges)),
		dependents: make(map[string][]string, len(reads)),
		unresolved: make(map[string]struct{}, len(unresolved)),
		closures:   make(map[string][]string),
		touched:    make(map[string][]string),
		provable:   true,
	}

	if err := g.addOperations(ops); err != nil {
		return PlanGraph{}, err
	}

	if err := g.addReads(reads); err != nil {
		return PlanGraph{}, err
	}

	if err := g.addUnresolved(unresolved); err != nil {
		return PlanGraph{}, err
	}

	if err := g.addEdges(edges); err != nil {
		return PlanGraph{}, err
	}

	if hasPlanCycle(g.edges) {
		return PlanGraph{}, fmt.Errorf("%w: the dependency edges hold a cycle", ErrPlanEdge)
	}

	return finishPlanGraph(g), nil
}

// finishPlanGraph marks the graph not provable when it holds an unprovable
// address or an unresolved token, and computes each closure.
func finishPlanGraph(g PlanGraph) PlanGraph {
	if len(g.unresolved) > 0 || g.holdsUnprovableAddress() {
		g.provable = false

		return g
	}

	g.indexTouched()

	closures, ok := computeClosures(g)
	if !ok {
		g.provable = false

		return g
	}

	g.closures = closures

	return g
}

// Operations returns the operations of the graph, in the order that the
// caller gave them.
func (g *PlanGraph) Operations() []Operation { return slices.Clone(g.ops) }

// Reads returns the read set of the graph, sorted.
func (g *PlanGraph) Reads() []string {
	out := make([]string, 0, len(g.reads))
	for read := range g.reads {
		out = append(out, read)
	}

	slices.Sort(out)

	return out
}

// Provable reports whether NewPlanGraph proved the graph: it is not the zero
// value, and no expression is unresolved, no address is a data source or a
// provider configuration, and no closure reached its limit.
func (g *PlanGraph) Provable() bool { return g.provable }

// addOperations validates the operations and records the write set.
func (g *PlanGraph) addOperations(ops []Operation) error {
	for _, op := range ops {
		if !validPlanAddress(op.Address) {
			return fmt.Errorf("%w: %s", ErrPlanAddress, ident.Echo(op.Address))
		}

		if !op.Kind.Valid() {
			return fmt.Errorf("%w: %s names an operation kind that is not known",
				ErrPlanOperation, ident.Echo(op.Address))
		}

		if _, ok := g.writes[op.Address]; ok {
			return fmt.Errorf("%w: %s", ErrPlanDuplicate, ident.Echo(op.Address))
		}

		g.writes[op.Address] = op.Kind
	}

	return nil
}

// addReads validates the read set.
func (g *PlanGraph) addReads(reads []string) error {
	for _, read := range reads {
		if !validPlanAddress(read) {
			return fmt.Errorf("%w: %s", ErrPlanAddress, ident.Echo(read))
		}

		g.reads[read] = struct{}{}
	}

	return nil
}

// addUnresolved validates the unresolved tokens.
func (g *PlanGraph) addUnresolved(tokens []string) error {
	for _, token := range tokens {
		if !validPlanReference(token) {
			return fmt.Errorf("%w: %s", ErrPlanAddress, ident.Echo(token))
		}

		g.unresolved[token] = struct{}{}
	}

	return nil
}

// addEdges validates the edges and records the reverse edges.
func (g *PlanGraph) addEdges(edges []Edge) error {
	seen := make(map[Edge]struct{}, len(edges))

	for _, e := range edges {
		if !validPlanAddress(e.From) || !validPlanAddress(e.To) {
			return fmt.Errorf("%w: %s reads %s", ErrPlanAddress, ident.Echo(e.From), ident.Echo(e.To))
		}

		// Defense in depth: hasPlanCycle refuses a self edge too. This check
		// stays so that the edge check does not rely on the cycle check.
		if e.From == e.To {
			return fmt.Errorf("%w: %s reads itself", ErrPlanEdge, ident.Echo(e.From))
		}

		// This check is the only layer that refuses an edge to an address
		// that the graph does not name: the closure walk trusts each node.
		if !g.knownAddress(e.To) {
			return fmt.Errorf("%w: %s is not in the plan", ErrPlanEdge, ident.Echo(e.To))
		}

		if _, ok := seen[e]; ok {
			continue
		}

		seen[e] = struct{}{}
		g.edges = append(g.edges, e)
		g.dependents[e.To] = append(g.dependents[e.To], e.From)
		g.reads[e.To] = struct{}{}
	}

	return nil
}

// NormalizeAddress removes each instance key from each segment of address, so
// that two instances of one resource, and the resource itself, compare equal:
// "aws_instance.web[0]" and "aws_instance.web" give "aws_instance.web".
func NormalizeAddress(address string) string {
	segments := splitPlanPath(address)

	for i, segment := range segments {
		if before, _, ok := strings.Cut(segment, "["); ok {
			segments[i] = before
		}
	}

	return strings.Join(segments, ".")
}

// indexTouched groups the addresses that the plan changes or reads by their
// normalized address, so that a counted resource and each of its instances
// meet.
func (g *PlanGraph) indexTouched() {
	for address := range g.writes {
		key := NormalizeAddress(address)
		g.touched[key] = append(g.touched[key], address)
	}

	for address := range g.reads {
		if _, ok := g.writes[address]; ok {
			continue
		}

		key := NormalizeAddress(address)
		g.touched[key] = append(g.touched[key], address)
	}

	for key := range g.touched {
		slices.Sort(g.touched[key])
	}
}

// touching returns the sorted addresses that the plan changes or reads and
// that have the same normalized address as addr. It matches an address with
// an instance key to the same address without it, and the reverse.
func (g *PlanGraph) touching(addr string) []string {
	return g.touched[NormalizeAddress(addr)]
}

// writesAddr reports whether the plan changes addr.
func (g *PlanGraph) writesAddr(addr string) bool {
	_, ok := g.writes[addr]

	return ok
}

// readsAddr reports whether the plan reads addr.
func (g *PlanGraph) readsAddr(addr string) bool {
	_, ok := g.reads[addr]

	return ok
}

// knownAddress reports whether the graph names addr in the plan or the prior
// state.
func (g *PlanGraph) knownAddress(addr string) bool {
	if g.writesAddr(addr) || g.readsAddr(addr) {
		return true
	}

	_, ok := g.unresolved[addr]

	return ok
}

// holdsUnprovableAddress reports an address that the checker never proves: a
// data source or a provider configuration.
func (g *PlanGraph) holdsUnprovableAddress() bool {
	for _, op := range g.ops {
		if planAddressKind(op.Address) != planResource {
			return true
		}
	}

	for read := range g.reads {
		if planAddressKind(read) != planResource {
			return true
		}
	}

	for _, e := range g.edges {
		if planAddressKind(e.From) != planResource || planAddressKind(e.To) != planResource {
			return true
		}
	}

	return false
}

// computeClosures computes the downstream closure of each replaced address.
func computeClosures(g PlanGraph) (map[string][]string, bool) {
	closures := make(map[string][]string, len(g.ops))

	for _, op := range g.ops {
		if !op.Kind.replaces() {
			continue
		}

		closure, ok := g.closure(op.Address)
		if !ok {
			return nil, false
		}

		closures[op.Address] = closure
	}

	return closures, true
}

// closure returns the downstream closure of start, sorted. It returns false
// when the walk reaches its node or edge limit.
func (g *PlanGraph) closure(start string) ([]string, bool) {
	seen := map[string]struct{}{start: {}}
	queue := slices.Clone(g.dependents[start])
	closure := make([]string, 0, len(queue))
	visitedEdges := 0

	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]

		if _, ok := seen[node]; ok {
			continue
		}

		seen[node] = struct{}{}

		// The walk trusts each node: addEdges refuses an edge to an address
		// that the graph does not name, and finishPlanGraph marks a graph with
		// a data source, a provider configuration or an unresolved token not
		// provable before any walk runs. Only the node limit is left here.
		if len(closure) >= maxClosureNodes {
			return nil, false
		}

		closure = append(closure, node)

		var ok bool

		queue, visitedEdges, ok = g.expandClosure(queue, seen, node, visitedEdges)
		if !ok {
			return nil, false
		}
	}

	slices.Sort(closure)

	return closure, true
}

// expandClosure adds the readers of node to the queue.
func (g *PlanGraph) expandClosure(
	queue []string, seen map[string]struct{}, node string, visited int,
) ([]string, int, bool) {
	for _, next := range g.dependents[node] {
		visited++
		if visited > maxClosureEdges {
			return nil, 0, false
		}

		if _, ok := seen[next]; !ok {
			queue = append(queue, next)
		}
	}

	return queue, visited, true
}

// ProveReplaceDisjoint proves that each replacement of a is disjoint from b
// and that each replacement of b is disjoint from a. A replacement X of a is
// disjoint only when X is not in the read set or the write set of b, each
// address of the downstream closure of X is in the write set of a, no address
// of the closure is in the read set or the write set of b, no address of b
// reads an address of the closure, and both graphs are provable.
func ProveReplaceDisjoint(a, b PlanGraph) ConflictResult {
	// Defense in depth: the conflict checker (conflictcheck inputConflict)
	// refuses a graph that is not provable too. This check stays so that a
	// caller of this function cannot skip it, and it does not rely on that
	// checker.
	if !a.provable || !b.provable {
		return ConflictResult{Disjoint: false, Resources: nil, Reason: ReasonClosureUnproven}
	}

	if res, ok := a.proveReplacements(b); !ok {
		return res
	}

	if res, ok := b.proveReplacements(a); !ok {
		return res
	}

	return ConflictResult{Disjoint: true, Resources: nil, Reason: ""}
}

// proveReplacements proves each replacement of g against other.
func (g *PlanGraph) proveReplacements(other PlanGraph) (ConflictResult, bool) {
	for _, op := range g.ops {
		if !op.Kind.replaces() {
			continue
		}

		if res, hit := g.proveOne(op.Address, other); hit {
			return res, false
		}
	}

	return ConflictResult{Disjoint: true, Resources: nil, Reason: ""}, true
}

// proveOne proves one replaced address against other. It reports a conflict
// when the other plan reaches the replaced address, when the plan does not
// change one address of the closure, or when the other plan touches the
// closure.
func (g *PlanGraph) proveOne(replaced string, other PlanGraph) (ConflictResult, bool) {
	if res, hit := other.reaches(replaced); hit {
		return res, true
	}

	closure := g.closures[replaced]

	if res, hit := g.closureNotWritten(replaced, closure); hit {
		return res, true
	}

	return other.touchesClosure(replaced, closure)
}

// reaches reports a conflict when the plan reads or writes addr.
func (g *PlanGraph) reaches(addr string) (ConflictResult, bool) {
	matches := g.touching(addr)
	if len(matches) == 0 {
		return ConflictResult{Disjoint: false, Resources: nil, Reason: ""}, false
	}

	return ConflictResult{
		Disjoint:  false,
		Resources: collisionResources(addr, matches[0], g),
		Reason:    ReasonClosureReachesOtherPlan,
	}, true
}

// closureNotWritten reports a conflict when the plan does not change one
// address of the closure of replaced.
func (g *PlanGraph) closureNotWritten(replaced string, closure []string) (ConflictResult, bool) {
	for _, address := range closure {
		if !g.writesAddr(address) {
			return ConflictResult{
				Disjoint:  false,
				Resources: collisionResources(replaced, address, g),
				Reason:    ReasonClosureNotInWriteSet,
			}, true
		}
	}

	return ConflictResult{Disjoint: false, Resources: nil, Reason: ""}, false
}

// touchesClosure reports a conflict when the plan reads or writes one address
// of the closure, or reads one through an edge.
func (g *PlanGraph) touchesClosure(replaced string, closure []string) (ConflictResult, bool) {
	closureSet := make(map[string]struct{}, len(closure))
	for _, address := range closure {
		closureSet[NormalizeAddress(address)] = struct{}{}
	}

	for _, address := range closure {
		if matches := g.touching(address); len(matches) > 0 {
			return ConflictResult{
				Disjoint:  false,
				Resources: collisionResources(replaced, matches[0], g),
				Reason:    ReasonClosureReachesOtherPlan,
			}, true
		}
	}

	// Defense in depth: the loop above catches each edge whose target is read
	// or written, so this loop is not reachable through NewPlanGraph today.
	// It stays so that a graph with an edge that the index does not hold is
	// still a conflict, and it does not rely on the index. An internal test
	// calls it directly.
	for _, e := range g.edges {
		if _, ok := closureSet[NormalizeAddress(e.To)]; !ok {
			continue
		}

		return ConflictResult{
			Disjoint:  false,
			Resources: collisionResources(replaced, e.To, g),
			Reason:    ReasonClosureReachesOtherPlan,
		}, true
	}

	return ConflictResult{Disjoint: false, Resources: nil, Reason: ""}, false
}

// collisionResources names the replaced address, the colliding address and
// each address of other that reads the colliding address. The result is
// sorted and holds no duplicate.
func collisionResources(replaced, colliding string, other *PlanGraph) []string {
	out := []string{replaced, colliding}

	for _, e := range other.edges {
		if e.To == colliding && (other.writesAddr(e.From) || other.readsAddr(e.From)) {
			out = append(out, e.From)
		}
	}

	slices.Sort(out)

	return slices.Compact(out)
}

// replaces reports whether k is one order of a replace.
func (k OperationKind) replaces() bool {
	return k == OperationReplaceCreateFirst || k == OperationReplaceDeleteFirst
}

// planAddressKindValue is the kind of one address.
type planAddressKindValue int

const (
	planResource planAddressKindValue = iota
	planDataSource
	planProvider
)

// planAddressKind reports whether addr names a resource, a data source or a
// provider configuration.
func planAddressKind(addr string) planAddressKindValue {
	segments := splitPlanPath(addr)

	i := 0
	for i+1 < len(segments) && segments[i] == "module" {
		i += 2
	}

	if i >= len(segments) {
		return planResource
	}

	switch segments[i] {
	case "data":
		return planDataSource
	case "provider":
		return planProvider
	default:
		return planResource
	}
}

// validPlanAddress reports whether s is an OpenTofu resource address, a data
// source address, a provider configuration address or a module path followed
// by one of them.
// Defense in depth: the plan decoder in internal/tofuplan checks each address
// with the same limits when it reads one. This check stays because the graph
// can come from another source. It does not rely on that decoder.
func validPlanAddress(s string) bool {
	if s == "" || len(s) > maxPlanAddressLength || ident.HasHidden(s) || strings.Contains(s, "..") {
		return false
	}

	i, ok := scanPlanModulePath(s)
	if !ok {
		return false
	}

	if strings.HasPrefix(s[i:], "provider.") {
		return validPlanProviderTail(s, i)
	}

	if strings.HasPrefix(s[i:], "data.") {
		i += len("data.")
	}

	return validPlanResourceTail(s, i)
}

// IsPlanAddress reports whether s is an address that a plan graph accepts:
// a resource, a data source or a provider configuration, with an optional
// module path. A plan decoder uses it to refuse an address before it joins,
// copies or scans the address, so that the decoder and the graph use one
// grammar.
func IsPlanAddress(s string) bool {
	return validPlanAddress(s)
}

// IsPlanModuleAddress reports whether s is the address of a module, for
// example "module.a" or "module.a[0].module.b". It uses the grammar of
// IsPlanAddress and checks the length before any scan.
func IsPlanModuleAddress(s string) bool {
	if s == "" || len(s) > maxPlanAddressLength || ident.HasHidden(s) || strings.Contains(s, "..") {
		return false
	}

	i, ok := scanPlanModulePath(s + ".")

	return ok && i == len(s)+1 && strings.HasPrefix(s, "module.")
}

// IsPlanReference reports whether s is a token that a plan graph accepts
// in its unresolved list. A plan decoder uses it for each name or reference
// that is not an address.
func IsPlanReference(s string) bool {
	return validPlanReference(s)
}

// scanPlanModulePath scans the module steps of an address.
func scanPlanModulePath(s string) (int, bool) {
	i := 0

	for strings.HasPrefix(s[i:], "module.") {
		i += len("module.")

		next, ok := scanPlanName(s, i)
		if !ok {
			return 0, false
		}

		i = next

		if i < len(s) && s[i] == '[' {
			next, ok = scanPlanIndex(s, i)
			if !ok {
				return 0, false
			}

			i = next
		}

		if i >= len(s) || s[i] != '.' {
			return 0, false
		}

		i++
	}

	return i, true
}

// validPlanProviderTail reports whether the tail of a provider address is
// valid.
func validPlanProviderTail(s string, i int) bool {
	i += len("provider.")

	next, ok := scanPlanName(s, i)
	if !ok {
		return false
	}

	i = next

	if i < len(s) && s[i] == '.' {
		i++

		next, ok = scanPlanName(s, i)
		if !ok {
			return false
		}

		i = next
	}

	return i == len(s)
}

// validPlanResourceTail reports whether the tail of a resource address is
// valid.
func validPlanResourceTail(s string, i int) bool {
	next, ok := scanPlanName(s, i)
	if !ok {
		return false
	}

	i = next

	if i >= len(s) || s[i] != '.' {
		return false
	}

	i++

	next, ok = scanPlanName(s, i)
	if !ok {
		return false
	}

	i = next

	if i < len(s) && s[i] == '[' {
		next, ok = scanPlanIndex(s, i)
		if !ok {
			return false
		}

		i = next
	}

	return i == len(s)
}

// validPlanReference reports whether s is a token that a plan may name in its
// unresolved list: a reference such as a module output or a root variable.
// Defense in depth: the plan decoder in internal/tofuplan checks each address
// with the same limits when it reads one. This check stays because the graph
// can come from another source. It does not rely on that decoder.
func validPlanReference(s string) bool {
	if s == "" || len(s) > maxPlanAddressLength || !utf8.ValidString(s) || ident.HasHidden(s) ||
		strings.Contains(s, "..") {
		return false
	}

	for i := range len(s) {
		if !planReferenceByte(s[i]) {
			return false
		}
	}

	return true
}

// planReferenceByte reports whether c may appear in a plan reference.
func planReferenceByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '.', c == '_', c == '-', c == '[', c == ']', c == '"', c == '*', c == '/', c == ':':
		return true
	default:
		return false
	}
}

// scanPlanName scans one identifier of an address. It returns the position
// after the identifier.
func scanPlanName(s string, i int) (int, bool) {
	start := i

	for i < len(s) && planNameByte(s[i]) {
		i++
	}

	if i == start || !planNameStart(s[start]) {
		return i, false
	}

	return i, true
}

// planNameByte reports whether c may appear inside one identifier.
func planNameByte(c byte) bool {
	return planNameStart(c) || c >= '0' && c <= '9' || c == '-'
}

// planNameStart reports whether c may start one identifier.
func planNameStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
}

// scanPlanIndex scans one index of an address. It returns the position after
// the closing bracket.
func scanPlanIndex(s string, i int) (int, bool) {
	if i >= len(s) || s[i] != '[' {
		return i, false
	}

	i++

	var ok bool

	if i < len(s) && s[i] == '"' {
		i, ok = scanPlanQuotedKey(s, i)
	} else {
		i, ok = scanPlanNumericKey(s, i)
	}

	if !ok || i >= len(s) || s[i] != ']' {
		return i, false
	}

	return i + 1, true
}

// scanPlanQuotedKey scans one quoted instance key. The key is data, so the
// scan accepts each byte that is not a control byte. The whole-text checks of
// validPlanAddress refuse control, format, line and paragraph separator
// characters and "..". A filler letter such as U+3164 is a letter, so a quoted
// key may hold it.
func scanPlanQuotedKey(s string, i int) (int, bool) {
	i++

	for i < len(s) {
		switch {
		case s[i] == '\\':
			i += 2
			if i > len(s) {
				return i, false
			}
		case s[i] == '"':
			return i + 1, true
		case s[i] < ' ':
			return i, false
		default:
			i++
		}
	}

	return i, false
}

// scanPlanNumericKey scans one numeric instance key.
func scanPlanNumericKey(s string, i int) (int, bool) {
	start := i

	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}

	return i, i > start
}

// splitPlanPath splits s at the dots that are outside brackets and quotes.
func splitPlanPath(s string) []string {
	out := make([]string, 0, planPathSegments)
	start, depth := 0, 0

	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			i = skipPlanQuoted(s, i)
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		case '.':
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		default:
		}
	}

	return append(out, s[start:])
}

// skipPlanQuoted returns the position of the closing quote of the quoted
// instance key that starts at i. An unbalanced key ends at the end of s.
func skipPlanQuoted(s string, i int) int {
	i++

	for i < len(s) {
		switch s[i] {
		case '\\':
			i += 2
		case '"':
			return i
		default:
			i++
		}
	}

	return i
}

// hasPlanCycle reports whether the dependency edges hold a cycle.
func hasPlanCycle(edges []Edge) bool {
	indegree := make(map[string]int, len(edges))
	adjacency := make(map[string][]string, len(edges))

	for _, e := range edges {
		adjacency[e.From] = append(adjacency[e.From], e.To)

		if _, ok := indegree[e.From]; !ok {
			indegree[e.From] = 0
		}

		indegree[e.To]++
	}

	queue := make([]string, 0, len(indegree))

	for node, degree := range indegree {
		if degree == 0 {
			queue = append(queue, node)
		}
	}

	visited := 0

	for len(queue) > 0 {
		node := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		visited++

		for _, next := range adjacency[node] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}

	return visited != len(indegree)
}
