package tofuplan

import (
	"fmt"
	"io"
)

// maxModuleDepth bounds the nesting of the modules that ReadsDataSource walks.
const maxModuleDepth = 64

// The modes of a resource in a plan.
const (
	modeData    = "data"
	modeManaged = "managed"
)

// ReadsDataSource reports whether one plan JSON document reads a data source,
// in any module. It reads at most limit bytes, and never more than
// MaxPlanBytes.
//
// It returns false only for a proof: the plan holds a configuration and no
// error, and each resource of the configuration, the prior state, the planned
// values, the changes, the deferred changes and the drift is a managed
// resource. A plan that it cannot read completely is an error, and
// the caller treats an error as a plan that reads a data source. The
// configuration names each data source of the project, also one that has no
// instance and one that the plan already read, so it is required.
func ReadsDataSource(r io.Reader, limit int64) (bool, error) {
	doc, err := readPlanDocument(r, limit)
	if err != nil {
		return false, err
	}

	roots, err := planRoots(doc)
	if err != nil {
		return false, err
	}

	// Each part is read, also after a part that names a data source, so that a
	// damaged plan is an error whatever its other parts hold.
	//
	// Defense in depth: the configuration alone names each data source of a
	// plan that OpenTofu wrote. The other parts stay in the check so that a
	// plan whose configuration leaves one out does not pass, and they do not
	// rely on the configuration.
	found := false

	for _, read := range []func() (bool, error){
		func() (bool, error) { return configurationReadsData(roots.config, 0) },
		func() (bool, error) { return stateReadsData(roots.prior, 0) },
		func() (bool, error) { return stateReadsData(roots.planned, 0) },
		func() (bool, error) { return deferredReadsData(doc["deferred_changes"]) },
		func() (bool, error) { return listReadsData(doc["resource_changes"], "resource_changes") },
		func() (bool, error) { return listReadsData(doc["resource_drift"], "resource_drift") },
	} {
		data, readErr := read()
		if readErr != nil {
			return false, readErr
		}

		found = found || data
	}

	return found, nil
}

// moduleRoots are the root modules of the parts of a plan that nest modules.
type moduleRoots struct {
	config, prior, planned map[string]any
}

// planRoots returns the root modules of a complete plan. The configuration is
// required. The prior state and the planned values are nil when the plan has
// none.
func planRoots(doc map[string]any) (moduleRoots, error) {
	var none, roots moduleRoots

	// A configuration that is absent or is not an object has no root module, so
	// it stops at the check of the root module.
	config, _ := optionalObject(doc["configuration"])

	var ok bool

	roots.config, ok = optionalObject(config["root_module"])
	if !ok || roots.config == nil {
		return none, fmt.Errorf("%w: the configuration holds no root module", ErrPlanFormat)
	}

	if errored, isBool := doc["errored"].(bool); doc["errored"] != nil && (!isBool || errored) {
		return none, fmt.Errorf("%w: the plan ended with an error, so it is not complete", ErrPlanFormat)
	}

	planned, ok := optionalObject(doc["planned_values"])
	if !ok {
		return none, fmt.Errorf("%w: planned_values is not an object", ErrPlanFormat)
	}

	roots.planned, ok = optionalObject(planned["root_module"])
	if !ok {
		return none, fmt.Errorf("%w: planned_values holds no root module object", ErrPlanFormat)
	}

	roots.prior, ok = priorStateRoot(doc["prior_state"])
	if !ok {
		return none, fmt.Errorf("%w: prior_state does not hold one state", ErrPlanFormat)
	}

	return roots, nil
}

// configurationReadsData reports whether a module of the configuration, or a
// module that it calls, holds a data source.
func configurationReadsData(module map[string]any, depth int) (bool, error) {
	if depth > maxModuleDepth {
		return false, fmt.Errorf("%w: the modules nest more than %d levels", ErrPlanTooLarge, maxModuleDepth)
	}

	found, err := listReadsData(module["resources"], "the resources of a configuration module")
	if err != nil {
		return false, err
	}

	calls, ok := optionalObject(module["module_calls"])
	if !ok {
		return false, fmt.Errorf("%w: module_calls is not an object", ErrPlanFormat)
	}

	for _, value := range calls {
		call, isObject := value.(map[string]any)
		if !isObject {
			return false, fmt.Errorf("%w: a module call is not an object", ErrPlanFormat)
		}

		// A call with no module, or with an empty one, leaves its resources
		// unknown, so it proves nothing.
		child, isModule := call["module"].(map[string]any)
		if !isModule || len(child) == 0 {
			return false, fmt.Errorf("%w: a module call holds no module, or an empty one", ErrPlanFormat)
		}

		data, childErr := configurationReadsData(child, depth+1)
		if childErr != nil {
			return false, childErr
		}

		found = found || data
	}

	return found, nil
}

// stateReadsData reports whether a module of a state, or a child module of it,
// holds a data source. A nil module holds none.
func stateReadsData(module map[string]any, depth int) (bool, error) {
	if depth > maxModuleDepth {
		return false, fmt.Errorf("%w: the modules nest more than %d levels", ErrPlanTooLarge, maxModuleDepth)
	}

	found, err := listReadsData(module["resources"], "the resources of a state module")
	if err != nil {
		return false, err
	}

	children, ok := listOrNil(module["child_modules"])
	if !ok {
		return false, fmt.Errorf("%w: a state module holds no list of child modules", ErrPlanFormat)
	}

	for _, value := range children {
		child, isObject := value.(map[string]any)
		if !isObject {
			return false, fmt.Errorf("%w: a state child module is not an object", ErrPlanFormat)
		}

		data, childErr := stateReadsData(child, depth+1)
		if childErr != nil {
			return false, childErr
		}

		found = found || data
	}

	return found, nil
}

// deferredReadsData reports whether a deferred change is the read of a data
// source.
func deferredReadsData(value any) (bool, error) {
	deferred, ok := listOrNil(value)
	if !ok {
		return false, fmt.Errorf("%w: deferred_changes is not a list", ErrPlanFormat)
	}

	changes := make([]any, 0, len(deferred))

	for _, entry := range deferred {
		object, isObject := entry.(map[string]any)
		if !isObject {
			return false, fmt.Errorf("%w: an entry of deferred_changes is not an object", ErrPlanFormat)
		}

		changes = append(changes, object["resource_change"])
	}

	return listReadsData(changes, "deferred_changes")
}

// listReadsData reports whether a list of resources holds one with the mode
// data. A resource whose mode is not managed or data is an error: its effect
// on the plan is not known here. The name of the list is for the error only.
func listReadsData(value any, name string) (bool, error) {
	resources, ok := listOrNil(value)
	if !ok {
		return false, fmt.Errorf("%w: %s is not a list", ErrPlanFormat, name)
	}

	found := false

	for _, entry := range resources {
		resource, isObject := entry.(map[string]any)
		if !isObject {
			return false, fmt.Errorf("%w: %s holds an entry that is not an object", ErrPlanFormat, name)
		}

		switch resource["mode"] {
		case modeManaged:
		case modeData:
			found = true
		default:
			return false, fmt.Errorf("%w: %s holds a resource with the mode %s",
				ErrPlanFormat, name, echoValue(resource["mode"]))
		}
	}

	return found, nil
}
