// Package tofuplan decodes the plan-display part of an OpenTofu job into the
// plan graph of the review requests.
package tofuplan

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/reviewrequest"
)

// MaxPlanBytes is the largest plan that Decode reads.
const MaxPlanBytes int64 = 64 << 20

// maxExpressionDepth bounds the nesting of one configuration expression.
const maxExpressionDepth = 64

// maxResourceChanges bounds the resource changes of one plan.
const maxResourceChanges = 10_000

// maxReferences bounds the configuration references that Decode resolves in
// one plan.
const maxReferences = 100_000

// maxEdges bounds the dependency edges that Decode records for one plan.
const maxEdges = 200_000

// maxWork bounds the work of the whole decode. Each loop whose length depends
// on the input charges the budget before it runs (see charge). The unit is
// one visit of a reader, an owner, a target or an instance.
const maxWork = 500_000

// maxPriorInstances bounds the instances of the prior state that Decode
// records for one plan.
const maxPriorInstances = 100_000

// maxInstanceIndex bounds the number key of one instance of the prior state.
const maxInstanceIndex = 1 << 24

// errInstanceKey reports an instance key that is not a number or a string.
var errInstanceKey = errors.New("an instance key is not a valid number or string")

// pathSegments is the initial capacity of a split path.
const pathSegments = 4

// maxReferenceLength bounds one configuration reference, in bytes.
const maxReferenceLength = 512

// maxAddressLength bounds one address, one module name and one joined address
// of a plan, in bytes. The graph in pkg/reviewrequest holds the same bound.
const maxAddressLength = 512

// addressBytesPerUnit is the count of bytes of an address that cost one unit
// of the work budget, in addition to the one unit of the visit.
const addressBytesPerUnit = 64

// moduleCallPrefix is the first part of the address of a module call.
const moduleCallPrefix = "module."

// maxEchoedActions is the number of actions that an error message repeats.
// A plan may list many actions, and the message must stay short.
const maxEchoedActions = 4

// The names of the actions of a plan change.
const (
	actionCreate = "create"
	actionDelete = "delete"
	actionForget = "forget"
	actionNoOp   = "no-op"
	actionRead   = "read"
	actionUpdate = "update"

	// replaceActions is the count of actions of one replace.
	replaceActions = 2
)

// The errors of Decode. An adapter translates them, or treats them as a
// conflict.
var (
	// ErrPlanTooLarge reports a plan above the limit.
	ErrPlanTooLarge = errors.New("tofuplan: plan is too large")
	// ErrPlanFormat reports a plan that is not one known plan JSON document.
	ErrPlanFormat = errors.New("tofuplan: plan format is not valid")
)

// planBuilder accumulates the parts of one plan graph.
type planBuilder struct {
	ops        []reviewrequest.Operation
	writes     map[string]reviewrequest.OperationKind
	reads      map[string]struct{}
	edges      map[reviewrequest.Edge]struct{}
	unresolved map[string]struct{}
	known      map[string]struct{}

	// instances maps a normalized resource address to each known instance of
	// it: each resource change, planned or not, and each instance of the prior
	// state. It is built once, before the configuration is applied.
	instances   map[string][]string
	instanceSet map[string]struct{}
	references  int

	// work counts the visits that the loops of the decoder would make,
	// including visits that change nothing. It bounds the CPU of the loops,
	// which the count of edges does not. workLimit is true when a charge
	// passed maxWork or the edges passed maxEdges; Decode then refuses the
	// plan.
	work      int
	workLimit bool

	// priorInstances counts the instances of the prior state.
	priorInstances int
}

// Decode reads one plan JSON document and returns its plan graph. It reads at
// most limit bytes, and never more than MaxPlanBytes.
func Decode(r io.Reader, limit int64) (reviewrequest.PlanGraph, error) {
	doc, err := readPlanDocument(r, limit)
	if err != nil {
		return reviewrequest.PlanGraph{}, err
	}

	return decodePlanDocument(doc)
}

// readPlanDocument reads and validates the envelope of one plan document.
func readPlanDocument(r io.Reader, limit int64) (map[string]any, error) {
	size := limit
	if size <= 0 || size > MaxPlanBytes {
		size = MaxPlanBytes
	}

	body, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read the plan: %w", ErrPlanFormat, err)
	}

	if int64(len(body)) > size {
		return nil, fmt.Errorf("%w: the plan is larger than %d bytes", ErrPlanTooLarge, size)
	}

	var doc map[string]any

	if err := textbody.Unmarshal(body, &doc, textbody.Object(), textbody.AllowUnknownFields()); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPlanFormat, err)
	}

	if !knownPlanFormat(doc["format_version"]) {
		return nil, fmt.Errorf("%w: unknown format_version %s", ErrPlanFormat, echoValue(doc["format_version"]))
	}

	return doc, nil
}

// decodePlanDocument registers each part of one validated plan document.
func decodePlanDocument(doc map[string]any) (reviewrequest.PlanGraph, error) {
	b := newPlanBuilder()

	if err := b.registerPriorState(doc["prior_state"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	if err := b.registerChanges(doc["resource_changes"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	if err := b.registerDrift(doc["resource_drift"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	if err := b.addPriorStateEdges(doc["prior_state"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	if err := b.registerConfiguration(doc["configuration"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	if err := b.applyConfiguration(doc["configuration"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	if b.workLimit {
		return reviewrequest.PlanGraph{}, fmt.Errorf(
			"%w: the plan needs more than %d units of work or %d dependency edges", ErrPlanTooLarge, maxWork, maxEdges,
		)
	}

	if b.references > maxReferences {
		return reviewrequest.PlanGraph{}, fmt.Errorf("%w: the plan holds more than %d references",
			ErrPlanTooLarge, maxReferences)
	}

	if err := b.addRelevantAttributes(doc["relevant_attributes"]); err != nil {
		return reviewrequest.PlanGraph{}, b.stepError(err)
	}

	return b.graph()
}

// knownPlanFormat reports whether version is a plan format that the decoder
// knows.
func knownPlanFormat(version any) bool {
	text, ok := version.(string)
	if !ok {
		return false
	}

	switch text {
	case "1.0", "1.1", "1.2":
		return true
	default:
		return false
	}
}

// newPlanBuilder returns an empty builder.
func newPlanBuilder() *planBuilder {
	return &planBuilder{
		ops:        nil,
		writes:     map[string]reviewrequest.OperationKind{},
		reads:      map[string]struct{}{},
		edges:      map[reviewrequest.Edge]struct{}{},
		unresolved: map[string]struct{}{},
		known:      map[string]struct{}{},

		instances:   map[string][]string{},
		instanceSet: map[string]struct{}{},
		references:  0,

		work:           0,
		workLimit:      false,
		priorInstances: 0,
	}
}

// registerPriorState records the address of each resource of the prior state,
// so that a dependency can name it.
func (b *planBuilder) registerPriorState(state any) error {
	module, ok := priorStateRoot(state)
	if !ok {
		return fmt.Errorf("%w: prior_state does not hold one state", ErrPlanFormat)
	}

	if module == nil {
		return nil
	}

	return b.registerPriorModule("", module)
}

// stepError returns err, or the error for a spent work budget when the budget
// ended in the step. A step that stops at the end of the budget then gives the
// same error as one that runs to its end.
func (b *planBuilder) stepError(err error) error {
	if b.workLimit {
		return fmt.Errorf(
			"%w: the plan needs more than %d units of work or %d dependency edges", ErrPlanTooLarge, maxWork, maxEdges,
		)
	}

	return err
}

// registerPriorModule records the resources of one module of the prior state.
func (b *planBuilder) registerPriorModule(prefix string, module map[string]any) error {
	resources, err := stateModuleResources(module)
	if err != nil {
		return err
	}

	for _, resource := range resources {
		address, isString := b.addressText(resource["address"])
		if !isString {
			return fmt.Errorf("%w: a prior state resource has no valid address", ErrPlanFormat)
		}

		full, joined := b.joinAddress(prefix, address)
		if !joined {
			return fmt.Errorf("%w: the address of a prior state resource is not valid with its module",
				ErrPlanFormat)
		}

		b.known[full] = struct{}{}

		if instErr := b.registerPriorInstances(full, resource); instErr != nil {
			return instErr
		}
	}

	children, err := b.stateModuleChildren(prefix, module)
	if err != nil {
		return err
	}

	for _, child := range children {
		if err := b.registerPriorModule(child.prefix, child.module); err != nil {
			return err
		}
	}

	return nil
}

// registerPriorInstances records each instance of one resource of the prior
// state as a known instance. A resource with no instance key is its own
// instance.
func (b *planBuilder) registerPriorInstances(address string, resource map[string]any) error {
	instances, ok := listOrNil(resource["instances"])
	if !ok {
		return fmt.Errorf("%w: the state resource %s holds no list of instances", ErrPlanFormat, ident.Echo(address))
	}

	b.priorInstances += max(len(instances), 1)
	if b.priorInstances > maxPriorInstances {
		return fmt.Errorf("%w: the prior state holds more than %d instances", ErrPlanTooLarge, maxPriorInstances)
	}

	if len(instances) == 0 {
		b.addInstance(address)

		return nil
	}

	for _, value := range instances {
		instance, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a state instance is not an object", ErrPlanFormat)
		}

		key, err := instanceKeySuffix(instance["index_key"])
		if err != nil {
			return fmt.Errorf("%w: the state resource %s: %w", ErrPlanFormat, ident.Echo(address), err)
		}

		full, joined := b.joinInstanceKey(address, key)
		if !joined {
			return fmt.Errorf("%w: an instance address of the state resource %s is longer than %d bytes",
				ErrPlanFormat, ident.Echo(address), maxAddressLength)
		}

		b.addInstance(full)
	}

	return nil
}

// instanceKeySuffix returns the address suffix of one instance key: none for
// a missing key, [N] for a number and ["key"] for a string.
func instanceKeySuffix(key any) (string, error) {
	switch typed := key.(type) {
	case nil:
		return "", nil
	case float64:
		if typed < 0 || typed != math.Trunc(typed) || typed > maxInstanceIndex {
			return "", errInstanceKey
		}

		return "[" + strconv.FormatFloat(typed, 'f', -1, 64) + "]", nil
	case string:
		// Defense in depth: joinInstanceKey checks the joined address too. This
		// check stops the copy that strconv.Quote makes of a long key before
		// it starts, and it does not rely on that check.
		if len(typed) > maxAddressLength {
			return "", errInstanceKey
		}

		return "[" + strconv.Quote(typed) + "]", nil
	default:
		return "", errInstanceKey
	}
}

// addInstance records one known instance under its normalized address.
func (b *planBuilder) addInstance(address string) {
	if _, ok := b.instanceSet[address]; ok {
		return
	}

	b.instanceSet[address] = struct{}{}

	key := normalizePlanAddress(address)
	b.instances[key] = append(b.instances[key], address)
}

// registerDrift marks each address of the drift of the plan unresolved. The
// plan JSON does not name what a drift changes, so no plan with a drift is
// proven disjoint.
func (b *planBuilder) registerDrift(value any) error {
	drift, ok := listOrNil(value)
	if !ok {
		return fmt.Errorf("%w: resource_drift is not a list", ErrPlanFormat)
	}

	if len(drift) > maxResourceChanges {
		return fmt.Errorf("%w: the plan holds more than %d drifted resources", ErrPlanTooLarge, maxResourceChanges)
	}

	for _, entry := range drift {
		change, isObject := entry.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a drifted resource is not an object", ErrPlanFormat)
		}

		address, isString := b.addressText(change["address"])
		if !isString {
			return fmt.Errorf("%w: a drifted resource has no valid address", ErrPlanFormat)
		}

		b.known[address] = struct{}{}
		b.addUnresolved(address)
	}

	return nil
}

// stateModuleResources returns each resource object of one state module.
func stateModuleResources(module map[string]any) ([]map[string]any, error) {
	resources, ok := listOrNil(module["resources"])
	if !ok {
		return nil, fmt.Errorf("%w: a state module holds no list of resources", ErrPlanFormat)
	}

	out := make([]map[string]any, 0, len(resources))

	for _, value := range resources {
		resource, isObject := value.(map[string]any)
		if !isObject {
			return nil, fmt.Errorf("%w: a state resource is not an object", ErrPlanFormat)
		}

		out = append(out, resource)
	}

	return out, nil
}

// moduleChild is one child module of a state module, with its joined prefix.
type moduleChild struct {
	prefix string
	module map[string]any
}

// stateModuleChildren returns each child module of one state module.
func (b *planBuilder) stateModuleChildren(prefix string, module map[string]any) ([]moduleChild, error) {
	children, ok := listOrNil(module["child_modules"])
	if !ok {
		return nil, fmt.Errorf("%w: a state module holds no list of child modules", ErrPlanFormat)
	}

	out := make([]moduleChild, 0, len(children))

	for _, value := range children {
		child, isObject := value.(map[string]any)
		if !isObject {
			return nil, fmt.Errorf("%w: a state child module is not an object", ErrPlanFormat)
		}

		address, isString := b.addressText(child["address"])
		if !isString {
			return nil, fmt.Errorf("%w: a state child module has no valid address", ErrPlanFormat)
		}

		full, joined := b.joinAddress(prefix, address)
		if !joined {
			return nil, fmt.Errorf("%w: the address of a state child module is not valid with its module",
				ErrPlanFormat)
		}

		out = append(out, moduleChild{prefix: full, module: child})
	}

	return out, nil
}

// registerChanges records the operations of the resource changes and the
// address of each change.
func (b *planBuilder) registerChanges(value any) error {
	changes, ok := listOrNil(value)
	if !ok {
		return fmt.Errorf("%w: resource_changes is not a list", ErrPlanFormat)
	}

	if len(changes) > maxResourceChanges {
		return fmt.Errorf("%w: the plan holds more than %d resource changes", ErrPlanTooLarge, maxResourceChanges)
	}

	for _, changeValue := range changes {
		change, isObject := changeValue.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a resource change is not an object", ErrPlanFormat)
		}

		if err := b.registerChange(change); err != nil {
			return err
		}
	}

	return nil
}

// registerChange records one resource change.
func (b *planBuilder) registerChange(change map[string]any) error {
	address, ok := b.addressText(change["address"])
	if !ok {
		return fmt.Errorf("%w: a resource change has no valid address", ErrPlanFormat)
	}

	skip, err := b.registerChangeHeader(address, change)
	if err != nil || skip {
		return err
	}

	return b.registerChangeOperation(address, change)
}

// registerChangeHeader records the address and the unresolved markers of one
// resource change. It returns true when the change is not an operation of this
// plan.
func (b *planBuilder) registerChangeHeader(address string, change map[string]any) (bool, error) {
	deposed, err := optionalPlanString(change, "deposed")
	if err != nil {
		return false, err
	}

	if deposed != "" {
		// Defense in depth: a deposed object changes state at its address, and
		// the plan JSON does not name its reader. Mark the address unresolved
		// so that no plan with a deposed change is proven disjoint.
		b.known[address] = struct{}{}
		b.addUnresolved(address)

		return true, nil
	}

	b.known[address] = struct{}{}

	previous, err := optionalPlanString(change, "previous_address")
	if err != nil {
		return false, err
	}

	if previous != "" {
		b.addUnresolved(address)
	}

	mode, err := optionalPlanString(change, "mode")
	if err != nil {
		return false, err
	}

	switch mode {
	case "managed":
		b.addInstance(address)

		return false, nil
	case "data":
		b.addUnresolved(address)

		return true, nil
	default:
		return false, fmt.Errorf(
			"%w: the resource %s has the mode %s",
			ErrPlanFormat,
			ident.Echo(address),
			ident.Echo(mode),
		)
	}
}

// registerChangeOperation records the operation of one managed resource
// change.
func (b *planBuilder) registerChangeOperation(address string, change map[string]any) error {
	details, ok := change["change"].(map[string]any)
	if !ok {
		return fmt.Errorf("%w: the resource %s has no change", ErrPlanFormat, ident.Echo(address))
	}

	actions, ok := b.tokenList(details["actions"])
	if !ok {
		return fmt.Errorf("%w: the resource %s holds no list of actions", ErrPlanFormat, ident.Echo(address))
	}

	if details["importing"] != nil {
		b.addUnresolved(address)
	}

	action := planOperation(actions)
	if !action.ok {
		return fmt.Errorf(
			"%w: the resource %s has the actions %s",
			ErrPlanFormat,
			ident.Echo(address),
			ident.Echo(strings.Join(actions[:min(len(actions), maxEchoedActions)], ",")),
		)
	}

	if !action.present {
		return nil
	}

	b.ops = append(b.ops, reviewrequest.Operation{Address: address, Kind: action.kind})
	b.writes[address] = action.kind

	return nil
}

// planAction is the operation of one resource change.
type planAction struct {
	kind    reviewrequest.OperationKind
	present bool
	ok      bool
}

// planOperation maps the actions of one resource change to one operation.
func planOperation(actions []string) planAction {
	if len(actions) == replaceActions {
		return planReplace(actions)
	}

	if len(actions) != 1 {
		return planAction{kind: "", present: false, ok: false}
	}

	switch actions[0] {
	case actionNoOp, actionRead:
		return planAction{kind: "", present: false, ok: true}
	case actionCreate:
		return planAction{kind: reviewrequest.OperationCreate, present: true, ok: true}
	case actionUpdate:
		return planAction{kind: reviewrequest.OperationUpdate, present: true, ok: true}
	case actionDelete, actionForget:
		// A forget removes the object from the state without a destroy. The
		// checker never proves it disjoint.
		return planAction{kind: reviewrequest.OperationDelete, present: true, ok: true}
	default:
		return planAction{kind: "", present: false, ok: false}
	}
}

// planReplace maps the two actions of one replace to its kind.
func planReplace(actions []string) planAction {
	switch {
	case actions[0] == actionDelete && actions[1] == actionCreate:
		return planAction{kind: reviewrequest.OperationReplaceDeleteFirst, present: true, ok: true}
	case actions[0] == actionCreate && actions[1] == actionDelete:
		return planAction{kind: reviewrequest.OperationReplaceCreateFirst, present: true, ok: true}
	default:
		return planAction{kind: "", present: false, ok: false}
	}
}

// addPriorStateEdges adds one edge for each dependency of each resource
// instance of the prior state. A dependency that the state does not name
// makes its reader unresolved.
func (b *planBuilder) addPriorStateEdges(state any) error {
	module, ok := priorStateRoot(state)
	if !ok {
		return fmt.Errorf("%w: prior_state does not hold one state", ErrPlanFormat)
	}

	if module == nil {
		return nil
	}

	return b.addPriorModuleEdges("", module)
}

// addPriorModuleEdges adds the dependencies of one module of the prior state.
func (b *planBuilder) addPriorModuleEdges(prefix string, module map[string]any) error {
	resources, err := stateModuleResources(module)
	if err != nil {
		return err
	}

	for _, resource := range resources {
		err = b.addStateResourceEdges(prefix, resource)
		if err != nil {
			return err
		}
	}

	children, err := b.stateModuleChildren(prefix, module)
	if err != nil {
		return err
	}

	for _, child := range children {
		err = b.addPriorModuleEdges(child.prefix, child.module)
		if err != nil {
			return err
		}
	}

	return nil
}

// addStateResourceEdges adds the dependencies of one resource of the prior
// state.
func (b *planBuilder) addStateResourceEdges(prefix string, resource map[string]any) error {
	address, ok := b.addressText(resource["address"])
	if !ok {
		return fmt.Errorf("%w: a prior state resource has no valid address", ErrPlanFormat)
	}

	address, ok = b.joinAddress(prefix, address)
	if !ok {
		return fmt.Errorf("%w: the address of a prior state resource is not valid with its module", ErrPlanFormat)
	}

	dependencies, ok := b.addressList(resource["dependencies"])
	if !ok {
		return fmt.Errorf("%w: the state resource %s holds no list of dependencies", ErrPlanFormat, ident.Echo(address))
	}

	dependsOn, ok := b.addressList(resource["depends_on"])
	if !ok {
		return fmt.Errorf("%w: the state resource %s holds no list of depends_on", ErrPlanFormat, ident.Echo(address))
	}

	dependencies = append(dependencies, dependsOn...)

	instances, ok := listOrNil(resource["instances"])
	if !ok {
		return fmt.Errorf("%w: the state resource %s holds no list of instances", ErrPlanFormat, ident.Echo(address))
	}

	for _, value := range instances {
		instance, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: a state instance is not an object", ErrPlanFormat)
		}

		more, ok := b.addressList(instance["dependencies"])
		if !ok {
			return fmt.Errorf("%w: a state instance holds no list of dependencies", ErrPlanFormat)
		}

		dependencies = append(dependencies, more...)
	}

	b.applyStateDependencies(address, dependencies)

	return nil
}

// applyStateDependencies adds the edges from one state resource to its
// dependencies. A dependency on the unindexed address of a counted resource
// expands to each planned instance.
func (b *planBuilder) applyStateDependencies(address string, dependencies []string) {
	readers := b.instancesOf(address)
	if len(readers) == 0 {
		readers = []string{address}
	}

	unresolved := false

	// A repeated entry adds nothing, so each distinct entry is resolved once.
	for _, dependency := range uniqueStrings(dependencies) {
		// A dependency entry counts as a reference. Decode refuses the plan
		// after the walk, so stop the work here.
		if !b.countReference() {
			return
		}

		targets := b.closureTargets(dependency)
		if len(targets) == 0 {
			unresolved = true

			continue
		}

		b.addDependencies(readers, targets)
	}

	// The readers are marked once for each resource, not once for each entry.
	if unresolved {
		b.addUnresolvedOwners(readers)
	}
}

// uniqueStrings returns the values of list once each, in the order of the
// first use. It allocates only for a list with a repeat.
func uniqueStrings(list []string) []string {
	if len(list) <= 1 {
		return list
	}

	seen := make(map[string]struct{}, len(list))
	result := make([]string, 0, len(list))

	for _, value := range list {
		if _, ok := seen[value]; ok {
			continue
		}

		seen[value] = struct{}{}
		result = append(result, value)
	}

	return result
}

// countReference counts one configuration reference. It returns false when the
// work budget is spent or the plan holds too many references; the caller then
// stops, and Decode refuses the plan after the walk.
func (b *planBuilder) countReference() bool {
	if b.workLimit {
		return false
	}

	b.references++

	return b.references <= maxReferences
}

// registerConfiguration records the address of each resource and module call
// of the configuration.
func (b *planBuilder) registerConfiguration(configuration any) error {
	config, ok := optionalObject(configuration)
	if !ok {
		return fmt.Errorf("%w: configuration is not an object", ErrPlanFormat)
	}

	if config == nil {
		return nil
	}

	providers, ok := optionalObject(config["provider_config"])
	if !ok {
		return fmt.Errorf("%w: provider_config is not an object", ErrPlanFormat)
	}

	for key, value := range providers {
		// A value that is not an object is refused by applyConfiguration.
		var moduleAddress any

		if provider, isObject := value.(map[string]any); isObject {
			moduleAddress = provider["module_address"]
		}

		ref, err := b.providerAddress(key, moduleAddress)
		if err != nil {
			return err
		}

		b.known[ref.address] = struct{}{}
	}

	module, ok := optionalObject(config["root_module"])
	if !ok {
		return fmt.Errorf("%w: root_module is not an object", ErrPlanFormat)
	}

	return b.registerConfigurationModule("", module)
}

// registerConfigurationModule records one module of the configuration.
func (b *planBuilder) registerConfigurationModule(prefix string, module map[string]any) error {
	if module == nil {
		return nil
	}

	if err := b.registerConfigurationResources(prefix, module); err != nil {
		return err
	}

	calls, ok := optionalObject(module["module_calls"])
	if !ok {
		return fmt.Errorf("%w: module_calls is not an object", ErrPlanFormat)
	}

	return b.registerConfigurationCalls(prefix, calls)
}

// registerConfigurationResources records the address of each resource of one
// module of the configuration.
func (b *planBuilder) registerConfigurationResources(prefix string, module map[string]any) error {
	resources, ok := listOrNil(module["resources"])
	if !ok {
		return fmt.Errorf("%w: a configuration module holds no list of resources", ErrPlanFormat)
	}

	for _, value := range resources {
		resource, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a configuration resource is not an object", ErrPlanFormat)
		}

		address, isString := b.addressText(resource["address"])
		if !isString {
			return fmt.Errorf("%w: a configuration resource has no valid address", ErrPlanFormat)
		}

		full, joined := b.joinAddress(prefix, address)
		if !joined {
			return fmt.Errorf("%w: the address of a configuration resource is not valid with its module",
				ErrPlanFormat)
		}

		b.known[full] = struct{}{}
	}

	return nil
}

// registerConfigurationCalls records the address of each module call and the
// addresses of the module that it calls.
func (b *planBuilder) registerConfigurationCalls(prefix string, calls map[string]any) error {
	for name, value := range calls {
		call, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a module call is not an object", ErrPlanFormat)
		}

		callPrefix, named := b.moduleCallAddress(prefix, name)
		if !named {
			return fmt.Errorf("%w: a module call has a name that is not valid", ErrPlanFormat)
		}

		b.known[callPrefix] = struct{}{}

		child, ok := optionalObject(call["module"])
		if !ok {
			return fmt.Errorf("%w: a module call holds no module object", ErrPlanFormat)
		}

		if err := b.registerConfigurationModule(callPrefix, child); err != nil {
			return err
		}
	}

	return nil
}

// applyConfiguration adds the edges and the reads of the configuration.
func (b *planBuilder) applyConfiguration(configuration any) error {
	config, ok := optionalObject(configuration)
	if !ok {
		return fmt.Errorf("%w: configuration is not an object", ErrPlanFormat)
	}

	if config == nil {
		return nil
	}

	providers, ok := optionalObject(config["provider_config"])
	if !ok {
		return fmt.Errorf("%w: provider_config is not an object", ErrPlanFormat)
	}

	for key, value := range providers {
		provider, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a provider configuration is not an object", ErrPlanFormat)
		}

		ref, err := b.providerAddress(key, provider["module_address"])
		if err != nil {
			return err
		}

		b.applyProvider(ref.address, ref.prefix, provider)
	}

	module, ok := optionalObject(config["root_module"])
	if !ok {
		return fmt.Errorf("%w: root_module is not an object", ErrPlanFormat)
	}

	return b.applyConfigurationModule("", module)
}

// applyProvider adds the edges of one provider configuration and the read of
// each resource that it reads.
func (b *planBuilder) applyProvider(address, prefix string, provider map[string]any) {
	references, ok := collectReferences(provider["expressions"], 0)
	if !ok {
		b.addUnresolved(address)

		return
	}

	// A reference that the decoder cannot resolve makes the provider
	// unprovable, in the same way as for a resource. The provider reads at the
	// prefix of its module. A var.* reference reads no resource, so it is
	// ignored and the provider stays provable. In a module, the value of the
	// variable comes from the module call, and addModuleCallMarker marks the
	// call unresolved when an input is not a literal.
	if b.applyReferences(prefix, []string{address}, references) {
		b.addUnresolved(address)
	}
}

// applyConfigurationModule adds the edges and the reads of one module.
func (b *planBuilder) applyConfigurationModule(prefix string, module map[string]any) error {
	if module == nil {
		return nil
	}

	resources, ok := listOrNil(module["resources"])
	if !ok {
		return fmt.Errorf("%w: a configuration module holds no list of resources", ErrPlanFormat)
	}

	for _, value := range resources {
		resource, isObject := value.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a configuration resource is not an object", ErrPlanFormat)
		}

		if err := b.applyConfigurationResource(prefix, resource); err != nil {
			return err
		}
	}

	calls, ok := optionalObject(module["module_calls"])
	if !ok {
		return fmt.Errorf("%w: module_calls is not an object", ErrPlanFormat)
	}

	if err := b.applyModuleCalls(prefix, calls); err != nil {
		return err
	}

	outputs, ok := optionalObject(module["outputs"])
	if !ok {
		return fmt.Errorf("%w: outputs is not an object", ErrPlanFormat)
	}

	return b.applyOutputs(prefix, outputs)
}

// applyConfigurationResource adds the edges and the reads of one
// configuration resource.
func (b *planBuilder) applyConfigurationResource(prefix string, resource map[string]any) error {
	address, ok := b.addressText(resource["address"])
	if !ok {
		return fmt.Errorf("%w: a configuration resource has no valid address", ErrPlanFormat)
	}

	full, ok := b.joinAddress(prefix, address)
	if !ok {
		return fmt.Errorf("%w: the address of a configuration resource is not valid with its module", ErrPlanFormat)
	}

	owners := b.instancesOf(full)
	if len(owners) == 0 {
		// Defense in depth: an unchanged resource can read a replaced one, so
		// its edges stay in the graph. The plan does not write the reader, so
		// the closure test answers a conflict.
		owners = []string{full}
	}

	references, ok := collectReferences(resource["expressions"], 0)
	unresolved := !ok

	for _, key := range []string{"count_expression", "for_each_expression"} {
		more, moreOK := collectReferences(resource[key], 0)
		if !moreOK {
			unresolved = true

			continue
		}

		references = append(references, more...)
	}

	dependsOn, dependsOK := b.addressList(resource["depends_on"])
	if !dependsOK {
		return fmt.Errorf("%w: the configuration resource %s holds a depends_on that is not valid",
			ErrPlanFormat, ident.Echo(full))
	}

	// The owners are marked once for each resource, not once for each
	// reference or each failed part.
	if b.applyReferences(prefix, owners, append(references, dependsOn...)) || unresolved {
		b.addUnresolvedOwners(owners)
	}

	return nil
}

// applyModuleCalls adds the unresolved markers of each module call, then the
// edges of the module that it calls.
func (b *planBuilder) applyModuleCalls(prefix string, calls map[string]any) error {
	for name, value := range calls {
		call, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: a module call is not an object", ErrPlanFormat)
		}

		callPrefix, named := b.moduleCallAddress(prefix, name)
		if !named {
			return fmt.Errorf("%w: a module call has a name that is not valid", ErrPlanFormat)
		}

		if err := b.addModuleCallMarker(callPrefix, call); err != nil {
			return err
		}

		child, ok := optionalObject(call["module"])
		if !ok {
			return fmt.Errorf("%w: a module call holds no module object", ErrPlanFormat)
		}

		if err := b.applyConfigurationModule(callPrefix, child); err != nil {
			return err
		}
	}

	return nil
}

// addModuleCallMarker records that the decoder cannot prove what one module
// call reads.
func (b *planBuilder) addModuleCallMarker(callPrefix string, call map[string]any) error {
	// The list is read first, so that no path skips the check of its entries.
	dependsOn, ok := b.addressList(call["depends_on"])
	if !ok {
		return fmt.Errorf("%w: the module call %s holds a depends_on that is not valid",
			ErrPlanFormat, ident.Echo(callPrefix))
	}

	references, ok := collectReferences(call["expressions"], 0)
	if !ok {
		b.addUnresolved(callPrefix)

		return nil
	}

	// Any input that is not resolved marks the call: a resource, a local value
	// or an output of another module. A literal input and a var.* of the root
	// module read no resource, so they do not mark it.
	for _, reference := range references {
		if _, state := resolveReference(reference); state != referenceIgnored {
			b.addUnresolved(callPrefix)

			return nil
		}
	}

	if len(dependsOn) > 0 {
		b.addUnresolved(callPrefix)
	}

	return nil
}

// applyOutputs adds the reads of each output of one module.
func (b *planBuilder) applyOutputs(prefix string, outputs map[string]any) error {
	for name, value := range outputs {
		if !b.tokenOK(name) {
			return fmt.Errorf("%w: the output name %s is not valid", ErrPlanFormat, ident.Echo(name))
		}

		output, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: an output is not an object", ErrPlanFormat)
		}

		// The list is read first, so that no path skips the check of its
		// entries. An entry that is not valid refuses the document; only a
		// valid reference that cannot be resolved marks the output.
		dependsOn, ok := b.addressList(output["depends_on"])
		if !ok {
			return fmt.Errorf("%w: the output %s holds a depends_on that is not valid",
				ErrPlanFormat, ident.Echo(name))
		}

		references, ok := collectReferences(output["expression"], 0)
		if !ok {
			b.addUnresolved("output." + name)

			continue
		}

		b.applyReferences(prefix, nil, append(references, dependsOn...))
	}

	return nil
}

// applyReferences resolves each distinct reference and adds an edge from each
// owner to its target, and the read of the target. prefix is the module that
// holds the expression; a relative reference names a resource of that module.
// It returns true when a reference is unresolved; the caller then marks the
// owners once.
func (b *planBuilder) applyReferences(prefix string, owners, references []string) bool {
	unresolved := false

	for _, reference := range uniqueStrings(references) {
		if !b.countReference() {
			return unresolved
		}

		if b.applyReference(prefix, owners, reference) {
			unresolved = true
		}
	}

	return unresolved
}

// applyReference resolves one reference. It returns true when the decoder
// cannot resolve it.
func (b *planBuilder) applyReference(prefix string, owners []string, reference string) bool {
	target, state := resolveReference(reference)

	if state == referenceIgnored {
		return false
	}

	if state == referenceUnresolved {
		return true
	}

	full, joined := b.joinAddress(prefix, target)
	if !joined {
		return true
	}

	targets := b.closureTargets(full)
	if len(targets) == 0 {
		return true
	}

	b.addDependencies(owners, targets)

	return false
}

// closureTargets returns the addresses that one resolved reference target
// names: each planned instance of a counted or for_each resource, or the
// target itself when the plan knows it.
func (b *planBuilder) closureTargets(target string) []string {
	if instances := b.instancesOf(target); len(instances) > 0 {
		return instances
	}

	if _, ok := b.known[target]; ok {
		return []string{target}
	}

	return nil
}

// instancesOf returns each known instance that matches one configuration
// address: the instances of the plan and of the prior state, changed or not.
// It matches an address with count or for_each indexes to the same address
// without them. The caller must not change the result.
func (b *planBuilder) instancesOf(address string) []string {
	return b.instances[normalizePlanAddress(address)]
}

// addRelevantAttributes adds the read of each resource that the plan used.
func (b *planBuilder) addRelevantAttributes(value any) error {
	attributes, ok := listOrNil(value)
	if !ok {
		return fmt.Errorf("%w: relevant_attributes is not a list", ErrPlanFormat)
	}

	for _, attributeValue := range attributes {
		attribute, isObject := attributeValue.(map[string]any)
		if !isObject {
			return fmt.Errorf("%w: a relevant attribute is not an object", ErrPlanFormat)
		}

		resource, isValid := b.addressText(attribute["resource"])
		if !isValid {
			return fmt.Errorf("%w: a relevant attribute names no valid resource", ErrPlanFormat)
		}

		b.addRead(resource)
	}

	return nil
}

// graph builds the plan graph of the builder.
func (b *planBuilder) graph() (reviewrequest.PlanGraph, error) {
	reads := make([]string, 0, len(b.reads))
	for read := range b.reads {
		reads = append(reads, read)
	}

	slices.Sort(reads)

	edges := make([]reviewrequest.Edge, 0, len(b.edges))
	for edge := range b.edges {
		edges = append(edges, edge)
	}

	slices.SortFunc(edges, func(a, b reviewrequest.Edge) int {
		if a.From != b.From {
			return strings.Compare(a.From, b.From)
		}

		return strings.Compare(a.To, b.To)
	})

	unresolved := make([]string, 0, len(b.unresolved))
	for token := range b.unresolved {
		unresolved = append(unresolved, token)
	}

	slices.Sort(unresolved)

	graph, err := reviewrequest.NewPlanGraph(b.ops, reads, edges, unresolved)
	if err != nil {
		return reviewrequest.PlanGraph{}, fmt.Errorf("%w: %w", ErrPlanFormat, err)
	}

	return graph, nil
}

// addRead records one read.
func (b *planBuilder) addRead(address string) {
	if address == "" {
		return
	}

	b.reads[address] = struct{}{}
}

// charge adds n visits to the work budget of the decode. It returns false,
// and sets workLimit, when the budget is spent. Each loop whose length depends
// on the input charges before it runs and stops when charge returns false.
func (b *planBuilder) charge(n int) bool {
	if b.workLimit {
		return false
	}

	b.work += n
	if b.work > maxWork {
		b.workLimit = true

		return false
	}

	return true
}

// addDependencies records an edge from each reader to each target, except a
// reader that is the target, and the read of each target. The edge loop
// charges len(readers) x len(targets), and the read loop charges
// len(targets), before it runs.
func (b *planBuilder) addDependencies(readers, targets []string) {
	if !b.charge(len(readers)*len(targets) + len(targets)) {
		return
	}

	for _, target := range targets {
		for _, reader := range readers {
			if reader != target {
				b.addEdge(reviewrequest.Edge{From: reader, To: target})
			}
		}

		// Defense in depth: the edge names the dependency, so the dependency
		// is a read whether or not the plan changes its reader. The closure
		// test relies on both.
		b.addRead(target)
	}
}

// addEdge records one dependency edge.
func (b *planBuilder) addEdge(edge reviewrequest.Edge) {
	if len(b.edges) >= maxEdges {
		b.workLimit = true

		return
	}

	b.edges[edge] = struct{}{}
}

// addUnresolvedOwners records each owner as unresolved. It charges
// len(owners) before the loop.
func (b *planBuilder) addUnresolvedOwners(owners []string) {
	if !b.charge(len(owners)) {
		return
	}

	for _, owner := range owners {
		b.addUnresolved(owner)
	}
}

// addUnresolved records one address or expression that the decoder cannot
// resolve.
func (b *planBuilder) addUnresolved(token string) {
	if token == "" {
		return
	}

	b.unresolved[token] = struct{}{}
}

// referenceState is what a configuration reference names.
type referenceState int

const (
	// referenceIgnored is a reference that reads no resource.
	referenceIgnored referenceState = iota
	// referenceUnresolved is a reference that the decoder cannot resolve.
	referenceUnresolved
	// referenceResource is a reference that names a resource address.
	referenceResource
)

// resolveReference returns the resource address that reference names, when it
// names one.
func resolveReference(reference string) (string, referenceState) {
	// Defense in depth: Decode refuses a plan that is not valid UTF-8 before it
	// parses the plan (test "a plan that is not valid UTF-8"). The UTF-8 check
	// stays here so that this function never resolves a reference that holds
	// an invalid byte, and it does not rely on the decoder.
	if reference == "" || len(reference) > maxReferenceLength || !utf8.ValidString(reference) ||
		ident.HasHidden(reference) || strings.Contains(reference, "..") {
		return "", referenceUnresolved
	}

	segments := splitReference(reference)
	if len(segments) == 0 {
		return "", referenceUnresolved
	}

	prefix, i, ok := referenceModulePrefix(segments)
	if !ok || i >= len(segments) {
		return "", referenceUnresolved
	}

	return referenceTail(prefix, segments, i)
}

// referenceModulePrefix consumes the module steps of a reference.
func referenceModulePrefix(segments []string) (string, int, bool) {
	var prefix strings.Builder

	i := 0
	for i < len(segments) && segments[i] == "module" {
		if i+1 >= len(segments) {
			return "", i, false
		}

		prefix.WriteString("module.")
		prefix.WriteString(segments[i+1])
		prefix.WriteString(".")

		i += 2
	}

	return prefix.String(), i, true
}

// referenceTail resolves the part of a reference after its module steps.
func referenceTail(prefix string, segments []string, i int) (string, referenceState) {
	switch segments[i] {
	case "var":
		if prefix == "" {
			return "", referenceIgnored
		}

		return "", referenceUnresolved
	case "local", "module":
		return "", referenceUnresolved
	case "each", "count", "path", "terraform", "self":
		return "", referenceIgnored
	case "data":
		if i+2 >= len(segments) {
			return "", referenceUnresolved
		}

		return prefix + "data." + segments[i+1] + "." + segments[i+2], referenceResource
	default:
		if i+1 >= len(segments) {
			return "", referenceUnresolved
		}

		return prefix + segments[i] + "." + segments[i+1], referenceResource
	}
}

// splitReference splits a configuration reference at the dots that are
// outside brackets and quotes.
func splitReference(reference string) []string {
	return splitPath(reference)
}

// collectReferences returns each string of each references array in value.
func collectReferences(value any, depth int) ([]string, bool) {
	if depth > maxExpressionDepth {
		return nil, false
	}

	switch typed := value.(type) {
	case map[string]any:
		return collectMapReferences(typed, depth)
	case []any:
		return collectListReferences(typed, depth)
	default:
		return nil, true
	}
}

// collectMapReferences returns each reference of one expression object.
func collectMapReferences(value map[string]any, depth int) ([]string, bool) {
	var references []string

	for key, child := range value {
		if key == "references" {
			more, ok := collectReferenceList(child)
			if !ok {
				return nil, false
			}

			references = append(references, more...)

			continue
		}

		more, ok := collectReferences(child, depth+1)
		if !ok {
			return nil, false
		}

		references = append(references, more...)
	}

	return references, true
}

// collectReferenceList returns each string of one references array.
func collectReferenceList(value any) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}

	references := make([]string, 0, len(list))

	for _, item := range list {
		reference, isString := item.(string)
		// The length check comes first, so that no later step hashes or scans
		// a long reference.
		if !isString || len(reference) > maxReferenceLength {
			return nil, false
		}

		references = append(references, reference)
	}

	return references, true
}

// collectListReferences returns each reference of one expression list.
func collectListReferences(value []any, depth int) ([]string, bool) {
	var references []string

	for _, child := range value {
		more, ok := collectReferences(child, depth+1)
		if !ok {
			return nil, false
		}

		references = append(references, more...)
	}

	return references, true
}

// priorStateRoot returns the root module of a prior state, or nil when the
// state holds none.
func priorStateRoot(state any) (map[string]any, bool) {
	body, ok := optionalObject(state)
	if !ok {
		return nil, false
	}

	if body == nil {
		return nil, true
	}

	values, ok := optionalObject(body["values"])
	if !ok {
		return nil, false
	}

	if values == nil {
		return nil, true
	}

	return optionalObject(values["root_module"])
}

// optionalObject returns value as an object. A missing value is nil and valid.
func optionalObject(value any) (map[string]any, bool) {
	if value == nil {
		return nil, true
	}

	object, ok := value.(map[string]any)

	return object, ok
}

// optionalPlanString returns one optional string field of an object. A missing
// or null field is empty and valid.
func optionalPlanString(value map[string]any, key string) (string, error) {
	raw, ok := value[key]
	if !ok || raw == nil {
		return "", nil
	}

	text, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%w: %s is not a string", ErrPlanFormat, key)
	}

	return text, nil
}

// listOrNil returns value as a list. A missing value is nil and valid.
func listOrNil(value any) ([]any, bool) {
	if value == nil {
		return nil, true
	}

	list, ok := value.([]any)

	return list, ok
}

// addressList returns value as a list of addresses. A missing value is nil
// and valid. Each entry is checked, length first, and charged where the
// decoder reads it, so that no later step holds an unchecked string. It
// returns false for a value that is not a list or holds an entry that is not
// valid.
func (b *planBuilder) addressList(value any) ([]string, bool) {
	return b.textList(value, validAddressText)
}

// tokenList is addressList for a list of names or actions.
func (b *planBuilder) tokenList(value any) ([]string, bool) {
	return b.textList(value, validTokenText)
}

// textList returns value as a list of strings that valid accepts, and charges
// the bytes of each one. It stops at the first entry that is not valid or
// when the work budget ends.
func (b *planBuilder) textList(value any, valid func(string) bool) ([]string, bool) {
	list, ok := listOrNil(value)
	if !ok {
		return nil, false
	}

	out := make([]string, 0, len(list))

	for _, item := range list {
		text, ok := item.(string)
		if !ok || !valid(text) || !b.charge(1+len(text)/addressBytesPerUnit) {
			return nil, false
		}

		out = append(out, text)
	}

	return out, true
}

// providerRef is the graph address of a provider and the address of its module.
type providerRef struct {
	address string
	prefix  string
}

// providerAddress returns the address of one provider configuration and the
// prefix of its module. The key is "aws" or "aws.alias" in the root module,
// and "module.child:aws" in a module. The module comes from module_address
// when the plan gives it, and from the part of the key before the colon. The
// two must agree. The address has the form of the plan graph, for example
// "module.child.provider.aws". It refuses a key that is not a valid token and
// a module that is not valid, and it charges the bytes of the key.
func (b *planBuilder) providerAddress(key string, moduleAddress any) (providerRef, error) {
	if !b.tokenOK(key) {
		return providerRef{}, fmt.Errorf("%w: the provider key %s is not valid", ErrPlanFormat, ident.Echo(key))
	}

	prefix, name, hasModule := strings.Cut(key, ":")
	if !hasModule {
		prefix, name = "", key
	}

	if moduleAddress != nil {
		module, ok := b.addressText(moduleAddress)
		if !ok || !reviewrequest.IsPlanModuleAddress(module) || (prefix != "" && prefix != module) {
			return providerRef{}, fmt.Errorf(
				"%w: the module of the provider %s is not valid",
				ErrPlanFormat,
				ident.Echo(key),
			)
		}

		prefix = module
	}

	// Defense in depth: the IsPlanAddress check of the joined address below
	// is the other layer. This check stays, and does not rely on that one, so
	// that a new caller cannot skip it.
	if hasModule && !reviewrequest.IsPlanModuleAddress(prefix) {
		return providerRef{}, fmt.Errorf(
			"%w: the module of the provider %s is not valid",
			ErrPlanFormat,
			ident.Echo(key),
		)
	}

	address, ok := b.joinAddress(prefix, "provider."+name)
	if !ok || !reviewrequest.IsPlanAddress(address) {
		return providerRef{}, fmt.Errorf("%w: the provider key %s is not valid", ErrPlanFormat, ident.Echo(key))
	}

	return providerRef{address: address, prefix: prefix}, nil
}

// tokenOK reports whether s is a valid token, and it charges the bytes of s.
// The length check comes first, so that no scan reads a long text.
func (b *planBuilder) tokenOK(s string) bool {
	return validTokenText(s) && b.charge(1+len(s)/addressBytesPerUnit)
}

// validAddressText reports whether s can be an address or the address of a
// module. It uses the grammar of the plan graph, so that the decoder and the
// graph refuse the same text. The grammar checks the length first.
func validAddressText(s string) bool {
	return reviewrequest.IsPlanAddress(s) || reviewrequest.IsPlanModuleAddress(s)
}

// validTokenText reports whether s can be a name or an action: one token of
// the byte allowlist of the plan graph. The allowlist checks the length first.
func validTokenText(s string) bool {
	return reviewrequest.IsPlanReference(s)
}

// addressText returns the address that value holds, when value is a string
// that validAddressText accepts. It charges the bytes of the address to the
// work budget, so that a long but valid address also counts. It reads the
// length before any copy. It refuses an address in which MarkTexts replaced a text,
// because it does not tell which resource it names.
func (b *planBuilder) addressText(value any) (string, bool) {
	text, ok := value.(string)
	if !ok || !validAddressText(text) || strings.Contains(text, launcher.MaskText) {
		return "", false
	}

	if !b.charge(1 + len(text)/addressBytesPerUnit) {
		return "", false
	}

	return text, true
}

// joinAddress joins a module prefix and a relative address. It checks the
// length of each part before it builds the result, and it checks the result
// again. The caller has charged the bytes of the parts, so the join does not.
func (b *planBuilder) joinAddress(prefix, address string) (string, bool) {
	// Defense in depth: addressText and the result check below also stop a long
	// part. This check stays so that a caller cannot make the join copy a
	// huge part. It does not rely on the read check or on the result check.
	if len(prefix) > maxAddressLength || len(address) > maxAddressLength {
		return "", false
	}

	joined := joinPlanPrefix(prefix, address)
	// Defense in depth: the parts are valid, but the join of two valid parts
	// can exceed the limit. The check of the plan graph in pkg/reviewrequest
	// does not replace it, and it does not rely on the check of the parts.
	if !validAddressText(joined) {
		return "", false
	}

	return joined, true
}

// joinInstanceKey joins an address and the suffix of an instance key. It
// checks the sum of the lengths before the copy, and the result after it.
func (b *planBuilder) joinInstanceKey(address, key string) (string, bool) {
	// Defense in depth: this check stops the copy of a long join. It does not
	// rely on the result check below or on the check of the key.
	if len(address)+len(key) > maxAddressLength {
		return "", false
	}

	joined := address + key
	// Defense in depth: this check stops a result that the length check does
	// not see, for example "..". It does not rely on the length check above.
	if !validAddressText(joined) {
		return "", false
	}

	b.charge(1 + len(joined)/addressBytesPerUnit)

	return joined, true
}

// moduleCallAddress returns the address of the call of a module: the prefix,
// then "module." and the name. It checks the name before the join.
func (b *planBuilder) moduleCallAddress(prefix, name string) (string, bool) {
	// The length check comes first, so that the join below never copies a
	// long name.
	if len(name) > maxAddressLength || !validAddressText(moduleCallPrefix+name) {
		return "", false
	}

	b.charge(1 + len(name)/addressBytesPerUnit)

	return b.joinAddress(prefix, moduleCallPrefix+name)
}

// joinPlanPrefix joins a module prefix and a relative address. The caller has
// checked the length of both parts.
func joinPlanPrefix(prefix, address string) string {
	if prefix == "" || address == "" {
		return address
	}

	if address == prefix || strings.HasPrefix(address, prefix+".") {
		return address
	}

	return prefix + "." + address
}

// normalizePlanAddress removes each index from each segment of address, so two
// instances of one configuration address compare equal.
func normalizePlanAddress(address string) string {
	segments := splitPath(address)

	for i, segment := range segments {
		if before, _, ok := strings.Cut(segment, "["); ok {
			segments[i] = before
		}
	}

	return strings.Join(segments, ".")
}

// splitPath splits s at the dots that are outside brackets and quotes.
func splitPath(s string) []string {
	out := make([]string, 0, pathSegments)
	start, depth := 0, 0

	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			i = skipQuoted(s, i)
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

// skipQuoted returns the position of the closing quote of the quoted key that
// starts at i. An unbalanced key ends at the end of s.
func skipQuoted(s string, i int) int {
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

// echoValue returns the text of one plan value for an error message. It cuts
// a long or hidden text and shows a value that is not a string by its type.
func echoValue(value any) string {
	text, ok := value.(string)
	if !ok {
		return fmt.Sprintf("of type %T", value)
	}

	return ident.Echo(text)
}
