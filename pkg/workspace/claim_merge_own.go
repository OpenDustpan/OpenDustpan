package workspace

import (
	"context"
	"errors"
	"fmt"
	"maps"
)

// ownVersion returns the version that this attempt of the job committed last under
// the claim. One apply can upload its state more than once, and its own change is
// no change of another job. The bool is false when the attempt committed none:
// then each change after the base of the claim counts as the change of another
// writer.
//
// The stored claim, job and attempt of the version decide, never its content or
// its time. The attempt counts because a runner that takes the phase over reads
// the base again and does not know what the attempt before it made.
func (s *Service) ownVersion(ctx context.Context, sv *StateVersion, claim *Claim) (StateVersion, bool, error) {
	var none StateVersion

	own, err := s.states.LatestStateVersionOfClaim(ctx, sv.Workspace, claim.ID)
	if errors.Is(err, ErrStateVersionNotFound) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("read the last version of claim %s: %w", claim.ID, err)
	}

	if !madeByAttempt(&own, sv) {
		return none, false, nil
	}

	return own, true, nil
}

// ownDocument returns the document of ownVersion, or nil when the attempt committed
// no version.
func (s *Service) ownDocument(ctx context.Context, sv *StateVersion, claim *Claim) (map[string]any, error) {
	own, found, err := s.ownVersion(ctx, sv, claim)
	if err != nil {
		return nil, err
	}

	var doc map[string]any

	if !found {
		return doc, nil
	}

	doc, err = s.readStateDoc(ctx, own)
	if err != nil {
		return nil, fmt.Errorf("read the last version of claim %s: %w", claim.ID, err)
	}

	return doc, nil
}

// madeByAttempt reports whether the attempt that uploads sv made the version own.
//
// Defense in depth: the store selects own by the workspace and the claim, and only
// the job of a claim commits under it. The checks of the workspace, the status and
// the job do not rely on the store. They stay so that a store that returns another
// version never hides the change of another writer.
func madeByAttempt(own, sv *StateVersion) bool {
	attempt := sv.Origin.Attempt()

	return own.Workspace == sv.Workspace && own.Status == StatusFinalized &&
		own.Origin.Job == sv.Origin.Job && attempt.Known() && own.Origin.Attempt() == attempt
}

// ownBase returns the resources of base with each claimed instance in the form that
// it has in own, the last version of this attempt. The merge compares the upload
// and the current state with the result, so a change of a claimed instance after
// own is still the change of another writer. An instance outside the claim keeps
// its form of the base, because the client still has that form.
func ownBase(
	base, own map[string]map[string]any, claimed map[string]struct{},
) (map[string]map[string]any, error) {
	names := make(map[string]map[string]any, len(base)+len(own))
	maps.Copy(names, own)
	maps.Copy(names, base)

	out := make(map[string]map[string]any, len(names))

	for name, resource := range names {
		if err := checkTofuInstanceShapes(resource, nil); err != nil {
			return nil, fmt.Errorf("%w: %w", errBadState, err)
		}

		if ownResource, ok := own[name]; ok {
			if err := checkTofuInstanceShapes(ownResource, nil); err != nil {
				return nil, fmt.Errorf("%w: %w", errBadState, err)
			}
		}

		merged, err := cloneObject(resource)
		if err != nil {
			return nil, err
		}

		instances, err := ownInstances(instanceMap(base[name]), instanceMap(own[name]), claimed)
		if err != nil {
			return nil, err
		}

		if _, ok := base[name]; !ok && len(instances) == 0 {
			continue
		}

		merged[instancesMemberName] = sortedInstances(instances)
		out[name] = merged
	}

	return out, nil
}

// resourcesOfOwnBase returns ownBase of the resources of the document own, and
// refuses an upload that changes the provider of a resource that own holds.
func resourcesOfOwnBase(
	base map[string]map[string]any, own map[string]any, upload map[string]map[string]any, claimed map[string]struct{},
) (map[string]map[string]any, error) {
	ownResources, err := resourcesByBase(own)
	if err != nil {
		return nil, err
	}

	if providerChanged(ownResources, upload) {
		return nil, fmt.Errorf("%w: the upload changes the provider of a resource", ErrWholeUnitLocked)
	}

	return ownBase(base, ownResources, claimed)
}

// ownInstances returns the instances of base that are outside the claim and the
// claimed instances of own.
//
// The configured members of a claimed object keep their form of the base. Another
// job can change them, own then holds the change of that job, and the client does
// not have it.
func ownInstances(base, own instanceObjects, claimed map[string]struct{}) (instanceObjects, error) {
	out := make(instanceObjects, len(base)+len(own))

	for addr, objects := range base {
		if _, ok := claimed[addr]; !ok {
			out[addr] = objects
		}
	}

	for addr, objects := range own {
		if _, ok := claimed[addr]; !ok {
			continue
		}

		copied := make([]map[string]any, 0, len(objects))

		for _, object := range objects {
			c, err := cloneObject(object)
			if err != nil {
				return nil, err
			}

			setConfigured(c, objectWithKey(base[addr], tofuField(object, deposedFieldName)))
			copied = append(copied, c)
		}

		out[addr] = copied
	}

	return out, nil
}

// setConfigured gives object the configured members of from. A nil from changes
// nothing.
func setConfigured(object, from map[string]any) {
	if from == nil {
		return
	}

	for _, name := range configuredMembers() {
		value, ok := from[name]
		if !ok {
			delete(object, name)

			continue
		}

		object[name] = value
	}
}
