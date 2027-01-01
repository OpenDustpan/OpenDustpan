package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/ctxread"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrBaseSuperseded reports that the named base state version of an apply
// claim is no longer available.
var ErrBaseSuperseded = errors.New("base state version is superseded")

// ErrInstanceConflict reports that an upload changes an instance already
// changed after its base.
var ErrInstanceConflict = errors.New("upload changes an instance changed after the base")

// ErrWholeUnitLocked reports that a strict whole-unit case holds the whole
// workspace lock. Code rule: docs/reference/code-rules.md lists it.
var ErrWholeUnitLocked = errors.New("workspace holds the whole-unit lock")

// ErrSerialMismatch reports that the document of an upload under a claim has
// another serial than the one that the client declared for it. It matches
// ErrInvalidState.
var ErrSerialMismatch = fmt.Errorf(
	"%w: the serial of the state document differs from the declared serial", ErrInvalidState,
)

// errBadState reports malformed state. It matches ErrInvalidState.
var errBadState = fmt.Errorf("%w: invalid state JSON", ErrInvalidState)

// ErrOutsideClaim reports that an upload under a claim touches an instance
// outside its claim. It matches ErrInvalidState.
var ErrOutsideClaim = fmt.Errorf("%w: upload touches an instance outside its claim", ErrInvalidState)

// errEmptyUpload reports an upload with no resource instance change. It
// matches ErrInvalidState.
var errEmptyUpload = fmt.Errorf("%w: upload holds no resource instance change", ErrInvalidState)

// providerFieldName is the wire name of the provider of a state resource.
const providerFieldName = "provider"

// deposedFieldName is the member of an instance object that holds the key of a
// deposed object. The current object of an instance has no such member.
const deposedFieldName = "deposed"

type claimMerge struct {
	baseID     StateVersionID
	baseSerial int64
	claim      Claim
}

// leaseTime reads the clock only when there is a lease to check. A job
// normally has no lease. A local wrapper has one, and a damaged job claim
// can have one too. A failed clock read must not turn either into a live claim.
func (s *Service) leaseTime(ctx context.Context, claims ...Claim) (time.Time, error) {
	for i := range claims {
		if claims[i].State == ClaimAccepted && !claims[i].LeaseEndsAt.IsZero() {
			if s.registry == nil {
				return time.Time{}, fmt.Errorf("%w: claim registry", ErrMissingDependency)
			}
			return s.registry.readClock(ctx)
		}
	}
	return time.Time{}, nil
}

// claimEnded reports whether the claim c is ended at now: its state is ended,
// or it is accepted and its lease ended at or before now, as acceptedClaim
// reads it.
func claimEnded(c *Claim, now time.Time) bool {
	return c.State == ClaimEnded || c.LeaseEnded(now)
}

// newClaimMerge checks the claim that a merge runs under and the base of the
// claim. The claim must belong to the stored job of the version and to the
// workspace of the version, be accepted and not ended, and name base, a
// finalized version of the workspace. The fence is not checked here: the store
// checks it in the commit transaction.
//
// Defense in depth: claimForJob selects the claim by the same job and the same
// workspace, and the claim store lists the claims of one workspace. The
// workspace check and the job check below do not rely on claimForJob or on the
// claim store; they stay so that a new caller that skips claimForJob never
// merges under a claim of another job or workspace.
func newClaimMerge(nowClaim Claim, base StateVersion, sv *StateVersion, now time.Time) (claimMerge, error) {
	ws := sv.Workspace
	if nowClaim.WorkspaceID != ws {
		return claimMerge{}, fmt.Errorf("%w: claim workspace mismatch", ErrClaimNotFound)
	}
	if sv.Origin.Job == "" || nowClaim.JobID != sv.Origin.Job {
		return claimMerge{}, fmt.Errorf("%w: claim %s belongs to another job", ErrClaimNotFound, nowClaim.ID)
	}
	if claimEnded(&nowClaim, now) {
		return claimMerge{}, fmt.Errorf("%w: claim %s", ErrClaimEnded, nowClaim.ID)
	}
	if nowClaim.State != ClaimAccepted {
		return claimMerge{}, fmt.Errorf("%w: claim %s not accepted", ErrClaimNotFound, nowClaim.ID)
	}
	if base.ID != nowClaim.Base {
		return claimMerge{}, fmt.Errorf("%w: base %s", ErrBaseSuperseded, nowClaim.Base)
	}
	if base.Workspace != ws || base.Status != StatusFinalized {
		return claimMerge{}, fmt.Errorf("%w: base %s", ErrBaseSuperseded, nowClaim.Base)
	}
	return claimMerge{baseID: base.ID, baseSerial: base.Serial, claim: nowClaim}, nil
}

// acceptedClaim returns the accepted claim of jobID on workspace ws. The bool
// is false when jobID holds no accepted claim.
func (s *Service) acceptedClaim(ctx context.Context, ws ID, jobID string) (Claim, bool, error) {
	var none Claim
	claims, err := s.claims.ListClaims(ctx, ws)
	if err != nil {
		return none, false, fmt.Errorf("list claims of %s: %w", ws, err)
	}
	now, err := s.leaseTime(ctx, claims...)
	if err != nil {
		return none, false, err
	}
	for i := range claims {
		c := &claims[i]
		if c.JobID != jobID || c.State != ClaimAccepted {
			continue
		}
		if c.LeaseEnded(now) {
			return none, false, fmt.Errorf("%w: claim %s", ErrClaimEnded, c.ID)
		}
		return *c, true, nil
	}
	return none, false, refuseEndedWhole(claims, ws, jobID, now)
}

// ReadStateForClaim returns the named base state version of the accepted claim
// of jobID on workspace id. A claim of the whole workspace reads the current version,
// which is its base or a version of the job.
func (s *Service) ReadStateForClaim(ctx context.Context, id ID, jobID string) (StateVersion, error) {
	if s.claims == nil || jobID == "" {
		return s.Current(ctx, id)
	}
	c, ok, err := s.acceptedClaim(ctx, id, jobID)
	if err != nil {
		return StateVersion{}, err
	}
	if !ok {
		return s.Current(ctx, id)
	}
	if c.WorkspaceID == id && c.StrictCase == StrictWholeWorkspace {
		return s.readWhole(ctx, &c)
	}
	sv, err := s.ReadState(ctx, c.Base)
	if err != nil {
		if errors.Is(err, ErrStateVersionNotFound) {
			return StateVersion{}, fmt.Errorf("%w: %s", ErrBaseSuperseded, c.Base)
		}
		return StateVersion{}, err
	}
	// Defense in depth: claim registration checks that the base is a
	// finalized version of the workspace, and the claim store lists the claims
	// of one workspace. This check does not rely on either: a claim row with a
	// base of another workspace (a restored backup, a row from another
	// version, a later bug in a claim write) never serves the state of
	// another workspace. The merge checks the base again before its commit.
	if c.WorkspaceID != id || sv.Workspace != id || sv.Status != StatusFinalized {
		return StateVersion{}, fmt.Errorf("%w: base %s is not a finalized version of workspace %s",
			ErrBaseSuperseded, c.Base, id)
	}
	return sv, nil
}

func (s *Service) readStateDoc(ctx context.Context, sv StateVersion) (map[string]any, error) {
	rc, err := s.Open(ctx, sv)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(rc)
	closeErr := rc.Close()
	if err != nil {
		return nil, fmt.Errorf("read state %s: %w", sv.ID, err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close state %s: %w", sv.ID, closeErr)
	}
	return decodeStateObject(ctx, data)
}

func decodeStateObject(ctx context.Context, data []byte) (map[string]any, error) {
	doc, err := decodeBoundedState(ctx, data)
	if err != nil {
		return nil, err
	}
	obj, ok := doc.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: state is not an object", errBadState)
	}
	return obj, nil
}

func stateSerial(obj map[string]any) (int64, error) {
	switch v := obj[stateKeySerial].(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%w: serial", errBadState)
		}
		return n, nil
	case float64:
		return int64(v), nil
	default:
		return 0, fmt.Errorf("%w: serial", errBadState)
	}
}

func stateLineage(obj map[string]any) string {
	s, ok := obj["lineage"].(string)
	if !ok {
		return ""
	}
	return s
}

func claimAddresses(cl Claim) map[string]struct{} {
	out := make(map[string]struct{}, len(cl.Addresses))
	for _, a := range cl.Addresses {
		out[a] = struct{}{}
	}
	return out
}

func instanceAttrs(inst map[string]any) any {
	attrs, ok := inst["attributes"].(map[string]any)
	if !ok || attrs == nil {
		return map[string]any{}
	}
	return attrs
}

// refreshedMembers names the members of an instance object that OpenTofu can
// write again for each instance of a state when it refreshes the state or
// upgrades a provider, with no change to the resource. Outside the claim the
// merge keeps their stored form: the next refresh writes them again.
func refreshedMembers() []string {
	return []string{"private", "schema_version", "identity", "identity_schema_version", sensitiveMemberName}
}

// configuredMembers names the members of an instance object that OpenTofu copies
// from the configuration for each instance of a state. Outside the claim the
// merge takes them from the upload: no refresh of another state brings them back,
// and a lost skip_destroy destroys a resource that a person wants to keep.
func configuredMembers() []string {
	return []string{"dependencies", "create_before_destroy", "skip_destroy"}
}

// sameInstance reports whether two objects of an instance are equal. With exact
// it compares every member. Otherwise it skips the members that refreshedMembers
// and configuredMembers name. Each other member counts, also one that no list
// knows. A missing member equals null.
func sameInstance(a, b map[string]any, exact bool) bool {
	if !reflect.DeepEqual(instanceAttrs(a), instanceAttrs(b)) {
		return false
	}
	for _, object := range []map[string]any{a, b} {
		for name := range object {
			skip := name == "attributes" ||
				(!exact && (slices.Contains(refreshedMembers(), name) || slices.Contains(configuredMembers(), name)))
			if !skip && !reflect.DeepEqual(a[name], b[name]) {
				return false
			}
		}
	}
	return true
}

// sameObjects reports whether two lists hold equal objects, as sameInstance
// compares them.
func sameObjects(a, b []map[string]any, exact bool) bool {
	return slices.EqualFunc(a, b, func(x, y map[string]any) bool { return sameInstance(x, y, exact) })
}

// instanceObjects holds the objects of each instance address, in the order of
// their deposed keys. An address has more than one object when an apply made the
// new object and could not destroy the old one: the old one stays deposed.
type instanceObjects map[string][]map[string]any

func instanceMap(obj map[string]any) instanceObjects {
	instances := tofuInstances(obj)
	out := make(instanceObjects, len(instances))
	for _, inst := range instances {
		addr := tofuInstanceAddress(obj, inst)
		out[addr] = append(out[addr], inst)
	}
	for _, objects := range out {
		slices.SortStableFunc(objects, func(a, b map[string]any) int {
			return strings.Compare(tofuField(a, deposedFieldName), tofuField(b, deposedFieldName))
		})
	}
	return out
}

// checkOneObjectPerKey refuses an uploaded resource that holds two current
// objects of one instance, or two deposed objects with the same key. No state
// can hold both, and the merge cannot know which one is real.
func checkOneObjectPerKey(obj map[string]any) error {
	for addr, objects := range instanceMap(obj) {
		for i := 1; i < len(objects); i++ {
			if tofuField(objects[i-1], deposedFieldName) == tofuField(objects[i], deposedFieldName) {
				return fmt.Errorf("%w: %s has two objects with the same key", errBadState, addr)
			}
		}
	}
	return nil
}

// changedInstanceAddresses returns the instances that differ between two
// resources. It compares every member of the instances that exact names.
func changedInstanceAddresses(base, other map[string]any, exact map[string]struct{}) (map[string]struct{}, error) {
	if err := checkTofuInstanceShapes(base, nil); err != nil {
		return nil, fmt.Errorf("%w: %w", errBadState, err)
	}
	if err := checkTofuInstanceShapes(other, nil); err != nil {
		return nil, fmt.Errorf("%w: %w", errBadState, err)
	}
	bm := instanceMap(base)
	om := instanceMap(other)
	changed := map[string]struct{}{}
	for addr, bi := range bm {
		oi, ok := om[addr]
		if !ok {
			changed[addr] = struct{}{}
			continue
		}
		if _, every := exact[addr]; !sameObjects(bi, oi, every) {
			changed[addr] = struct{}{}
		}
	}
	for addr := range om {
		if _, ok := bm[addr]; !ok {
			changed[addr] = struct{}{}
		}
	}
	return changed, nil
}

func resourcesByBase(doc map[string]any) (map[string]map[string]any, error) {
	entries, skipped := tofuStateResources(doc)
	if entries == nil && skipped {
		return nil, fmt.Errorf("%w: %s", errBadState, resourcesMemberName)
	}
	out := make(map[string]map[string]any, len(entries))
	for _, e := range entries {
		out[tofuResourceBase(e.obj)] = e.obj
	}
	return out, nil
}

// mergeStrictOptions carries the merge modifiers that change the strict
// checks. A forced upload skips the lineage comparison, as a plain forced
// upload skips the lineage check, while it still holds the whole-unit lock
// for the other strict cases.
type mergeStrictOptions struct {
	forced bool
}

func topLevelEqual(a, b map[string]any, opts mergeStrictOptions) bool {
	keys := map[string]struct{}{}
	for _, doc := range []map[string]any{a, b} {
		for k := range doc {
			if k == resourcesMemberName || k == stateKeySerial {
				continue
			}
			if opts.forced && k == stateKeyLineage {
				continue
			}
			keys[k] = struct{}{}
		}
	}
	for k := range keys {
		if !reflect.DeepEqual(a[k], b[k]) {
			return false
		}
	}
	return true
}

func resourceLike(obj map[string]any) map[string]any {
	return map[string]any{
		typeFieldName:       tofuField(obj, typeFieldName),
		nameFieldName:       tofuField(obj, nameFieldName),
		modeFieldName:       tofuField(obj, modeFieldName),
		providerFieldName:   tofuField(obj, providerFieldName),
		moduleFieldName:     tofuField(obj, moduleFieldName),
		instancesMemberName: []any{},
	}
}

func sortedInstances(inst instanceObjects) []any {
	addrs := make([]string, 0, len(inst))
	for a := range inst {
		addrs = append(addrs, a)
	}
	slices.Sort(addrs)
	out := make([]any, 0, len(addrs))
	for _, a := range addrs {
		for _, object := range inst[a] {
			out = append(out, object)
		}
	}
	return out
}

func hasDataResource(doc map[string]any) bool {
	entries, _ := tofuStateResources(doc)
	for _, e := range entries {
		if tofuField(e.obj, "mode") == modeData {
			return true
		}
	}
	return false
}

func hasEncryptedEnvelope(doc map[string]any) bool {
	_, ok := doc["encrypted_data"]
	return ok
}

func providerOf(obj map[string]any) string {
	return tofuField(obj, providerFieldName)
}

func providerChanged(baseRes, otherRes map[string]map[string]any) bool {
	for b, baseObj := range baseRes {
		otherObj, ok := otherRes[b]
		if !ok {
			continue
		}
		if providerOf(baseObj) != providerOf(otherObj) {
			return true
		}
	}
	return false
}

// checkBaseSerial refuses a base document whose serial cannot be read, or
// differs from the serial of the base row.
//
// Defense in depth: checkMergeDocs and the merge itself also read the serial of
// the current document, and the current state may be the base. This check does
// not rely on them. It stays so that a damaged base document never passes as
// serial 0, which is a valid serial.
func checkBaseSerial(cm claimMerge, baseDoc map[string]any) error {
	baseSerial, err := stateSerial(baseDoc)
	if err != nil {
		return err
	}
	if baseSerial != cm.baseSerial {
		return fmt.Errorf("%w: base serial changed", ErrBaseSuperseded)
	}
	return nil
}

// checkLineagePair holds the whole-unit lock when the lineage of the current
// state drifted from the lineage of the base.
//
// Defense in depth: checkStrictContent compares the whole top level of the
// documents with topLevelEqual, and the lineage is part of it. This check does
// not rely on topLevelEqual; it stays so that a change of the comparison
// never lets a merge cross a lineage change.
func checkLineagePair(baseDoc, curDoc map[string]any) error {
	if stateLineage(baseDoc) != stateLineage(curDoc) {
		return fmt.Errorf("%w: lineage of the current state differs from the base", ErrWholeUnitLocked)
	}
	return nil
}

// checkStrictContent holds the whole-unit lock for the cases that the merge
// never takes apart: a lineage change of the upload, a data resource, and an
// encrypted envelope.
//
// Defense in depth: topLevelEqual compares every top-level member of the
// documents, so it also sees the encrypted envelope and, unless the upload is
// forced, the lineage. The lineage check and the envelope check below do not
// rely on topLevelEqual; they stay so that a change of the comparison never
// lets a merge cross them. The data resource check has no other layer, because
// topLevelEqual skips the resources.
func checkStrictContent(
	baseDoc, curDoc, uploadDoc map[string]any,
	opts mergeStrictOptions,
) error {
	if !opts.forced && stateLineage(uploadDoc) != stateLineage(curDoc) {
		return ErrWholeUnitLocked
	}
	if hasDataResource(baseDoc) || hasDataResource(curDoc) || hasDataResource(uploadDoc) {
		return ErrWholeUnitLocked
	}
	if hasEncryptedEnvelope(baseDoc) || hasEncryptedEnvelope(curDoc) || hasEncryptedEnvelope(uploadDoc) {
		return ErrWholeUnitLocked
	}
	if !topLevelEqual(baseDoc, uploadDoc, opts) || !topLevelEqual(curDoc, uploadDoc, opts) {
		return ErrWholeUnitLocked
	}
	return nil
}

func checkProviderUnchanged(baseDoc, curDoc, uploadDoc map[string]any) error {
	baseRes, err := resourcesByBase(baseDoc)
	if err != nil {
		return err
	}
	upRes, err := resourcesByBase(uploadDoc)
	if err != nil {
		return err
	}
	curRes, err := resourcesByBase(curDoc)
	if err != nil {
		return err
	}
	if providerChanged(baseRes, upRes) || providerChanged(baseRes, curRes) {
		return ErrWholeUnitLocked
	}
	return nil
}

func checkMergeDocs(
	cm claimMerge,
	baseDoc, curDoc, uploadDoc map[string]any,
	opts mergeStrictOptions,
) error {
	if _, err := stateSerial(curDoc); err != nil {
		return err
	}
	// A forced upload skips the serial and lineage checks, as a plain forced
	// upload does. The fence and the other strict cases still apply.
	if !opts.forced {
		if err := checkBaseSerial(cm, baseDoc); err != nil {
			return err
		}
		if err := checkLineagePair(baseDoc, curDoc); err != nil {
			return err
		}
	}
	if err := checkStrictContent(baseDoc, curDoc, uploadDoc, opts); err != nil {
		return err
	}
	return checkProviderUnchanged(baseDoc, curDoc, uploadDoc)
}

func checkInstanceConflicts(
	instChanges, curChanges map[string]struct{},
	upInst, curInst instanceObjects,
) error {
	for addr := range instChanges {
		if _, conflict := curChanges[addr]; !conflict {
			continue
		}
		ui, uok := upInst[addr]
		ci, cok := curInst[addr]
		if uok && cok && sameObjects(ui, ci, false) {
			continue
		}
		if !uok && !cok {
			continue
		}
		return fmt.Errorf("%w: %s", ErrInstanceConflict, addr)
	}
	return nil
}

type mergeViews struct {
	base    map[string]map[string]any
	cur     map[string]map[string]any
	upload  map[string]map[string]any
	allowed map[string]struct{}
	changed map[string]struct{}
	merged  map[string]map[string]any
	// again reports that this attempt of the job committed under the claim before.
	again bool
}

type baseResource struct {
	base   map[string]any
	upload map[string]any
	cur    map[string]any
	uOK    bool
	cOK    bool
}

func (v mergeViews) resourcesOf(b string) baseResource {
	bObj, bOK := v.base[b]
	if !bOK {
		bObj = map[string]any{typeFieldName: "", nameFieldName: "", instancesMemberName: []any{}}
	}
	uObj, uOK := v.upload[b]
	if !uOK {
		uObj = resourceLike(bObj)
	}
	cObj, cOK := v.cur[b]
	if !cOK {
		cObj = resourceLike(uObj)
	}
	return baseResource{base: bObj, upload: uObj, cur: cObj, uOK: uOK, cOK: cOK}
}

func (v mergeViews) uploadChanges(r baseResource) (map[string]struct{}, error) {
	if err := checkOneObjectPerKey(r.upload); err != nil {
		return nil, err
	}
	instChanges, err := changedInstanceAddresses(r.base, r.upload, v.allowed)
	if err != nil {
		return nil, err
	}
	for addr := range instChanges {
		if _, ok := v.allowed[addr]; !ok {
			return nil, fmt.Errorf("%w: %s", ErrOutsideClaim, addr)
		}
	}
	for addr := range instChanges {
		v.changed[addr] = struct{}{}
	}
	return instChanges, nil
}

func (v mergeViews) checkCurrent(r baseResource, instChanges map[string]struct{}) error {
	curChanges, err := changedInstanceAddresses(r.base, r.cur, nil)
	if err != nil {
		return err
	}
	return checkInstanceConflicts(instChanges, curChanges, instanceMap(r.upload), instanceMap(r.cur))
}

// configuredChanges returns the instances whose configured members differ between
// the base and the upload.
func configuredChanges(r baseResource) map[string]struct{} {
	upload := instanceMap(r.upload)
	out := map[string]struct{}{}
	for addr, objects := range instanceMap(r.base) {
		same := slices.EqualFunc(objects, upload[addr], func(a, b map[string]any) bool {
			return !slices.ContainsFunc(configuredMembers(), func(name string) bool {
				return !reflect.DeepEqual(a[name], b[name])
			})
		})
		if !same {
			out[addr] = struct{}{}
		}
	}
	return out
}

// takeConfigured sets the configured members of the objects of one instance to
// the ones of from. A member of an object that differs from the base keeps its
// form, and so does an object that base or from does not hold.
func takeConfigured(objects, base, from []map[string]any) {
	for _, object := range objects {
		key := tofuField(object, deposedFieldName)
		before, after := objectWithKey(base, key), objectWithKey(from, key)
		if before != nil && after != nil {
			copyConfigured(object, before, after)
		}
	}
}

// copyConfigured copies the configured members of after into object. A member of
// object that differs from the one of before keeps its form.
func copyConfigured(object, before, after map[string]any) {
	for _, name := range configuredMembers() {
		if !reflect.DeepEqual(object[name], before[name]) {
			continue
		}
		value, ok := after[name]
		if !ok {
			delete(object, name)
			continue
		}
		object[name] = value
	}
}

// objectWithKey returns the object with the deposed key, or nil. An empty key
// names the current object.
func objectWithKey(objects []map[string]any, key string) map[string]any {
	for _, object := range objects {
		if tofuField(object, deposedFieldName) == key {
			return object
		}
	}
	return nil
}

func (v mergeViews) writeBase(b string, r baseResource, instChanges map[string]struct{}) error {
	upInst := instanceMap(r.upload)
	mergedObj, err := cloneObject(r.cur)
	if err != nil {
		return err
	}
	mergedInst, curInst := instanceMap(mergedObj), instanceMap(r.cur)
	baseInst := instanceMap(r.base)
	for addr := range configuredChanges(r) {
		takeConfigured(mergedInst[addr], baseInst[addr], upInst[addr])
	}
	for addr := range instChanges {
		ui, ok := upInst[addr]
		if !ok {
			delete(mergedInst, addr)
			continue
		}
		objects := make([]map[string]any, 0, len(ui))
		for _, object := range ui {
			copied, cloneErr := cloneObject(object)
			if cloneErr != nil {
				return cloneErr
			}
			objects = append(objects, copied)
		}
		// A configured member that this job left alone keeps the form that another
		// job wrote after the base.
		takeConfigured(objects, baseInst[addr], curInst[addr])
		mergedInst[addr] = objects
	}
	mergedObj[instancesMemberName] = sortedInstances(mergedInst)
	if len(mergedInst) == 0 && !r.uOK && !r.cOK {
		delete(v.merged, b)
	} else {
		v.merged[b] = mergedObj
	}
	return nil
}

func (v mergeViews) mergeBase(b string) error {
	r := v.resourcesOf(b)
	instChanges, err := v.uploadChanges(r)
	if err != nil {
		return err
	}
	if len(instChanges) == 0 && len(configuredChanges(r)) == 0 {
		return nil
	}
	if err := v.checkCurrent(r, instChanges); err != nil {
		return err
	}
	return v.writeBase(b, r, instChanges)
}

// checkSupersededSet refuses an upload whose claim set holds an instance that
// a commit after the base changed and that the upload did not change. The job
// planned that instance from the base, so the base is superseded for its set.
// An instance that the upload changed too is an instance conflict, which
// mergeBase checks first.
func (v mergeViews) checkSupersededSet() error {
	bases := map[string]struct{}{}
	for b := range v.base {
		bases[b] = struct{}{}
	}
	for b := range v.cur {
		bases[b] = struct{}{}
	}
	for b := range bases {
		bObj, ok := v.base[b]
		if !ok {
			bObj = map[string]any{typeFieldName: "", nameFieldName: "", instancesMemberName: []any{}}
		}
		cObj, ok := v.cur[b]
		if !ok {
			cObj = resourceLike(bObj)
		}
		curChanges, err := changedInstanceAddresses(bObj, cObj, nil)
		if err != nil {
			return err
		}
		for addr := range curChanges {
			_, claimed := v.allowed[addr]
			_, uploaded := v.changed[addr]
			if claimed && !uploaded {
				return fmt.Errorf("%w: %s changed after the base", ErrBaseSuperseded, addr)
			}
		}
	}
	return nil
}

// mergeAll merges each resource of the base and of the upload, refuses an
// upload with no change, and refuses a base that is superseded for the claim.
func (v mergeViews) mergeAll() error {
	bases := map[string]struct{}{}
	for b := range v.base {
		bases[b] = struct{}{}
	}
	for b := range v.upload {
		bases[b] = struct{}{}
	}
	for b := range bases {
		if err := v.mergeBase(b); err != nil {
			return err
		}
	}
	// A later upload of one apply can hold the state that the attempt already
	// stored. Its refusal would end an apply that changed resources.
	if len(v.changed) == 0 && !v.again {
		return errEmptyUpload
	}
	return v.checkSupersededSet()
}

func orderedResources(curDoc, uploadDoc map[string]any, merged map[string]map[string]any) []any {
	curEntries, _ := tofuStateResources(curDoc)
	upEntries, _ := tofuStateResources(uploadDoc)
	seen := map[string]struct{}{}
	out := make([]any, 0, len(merged))
	for _, e := range curEntries {
		b := tofuResourceBase(e.obj)
		seen[b] = struct{}{}
		if mr, ok := merged[b]; ok {
			out = append(out, mr)
		}
	}
	for _, e := range upEntries {
		b := tofuResourceBase(e.obj)
		if _, ok := seen[b]; ok {
			continue
		}
		seen[b] = struct{}{}
		if mr, ok := merged[b]; ok {
			out = append(out, mr)
		}
	}
	return out
}

func mergeClaimState(
	cm claimMerge,
	docs mergeDocs,
	uploadDoc map[string]any,
	opts mergeStrictOptions,
) (map[string]any, map[string]struct{}, error) {
	baseDoc, curDoc := docs.base, docs.cur
	if err := checkMergeDocs(cm, baseDoc, curDoc, uploadDoc, opts); err != nil {
		return nil, nil, err
	}
	baseRes, err := resourcesByBase(baseDoc)
	if err != nil {
		return nil, nil, err
	}
	curRes, err := resourcesByBase(curDoc)
	if err != nil {
		return nil, nil, err
	}
	upRes, err := resourcesByBase(uploadDoc)
	if err != nil {
		return nil, nil, err
	}

	allowed := claimAddresses(cm.claim)
	if docs.own != nil {
		baseRes, err = resourcesOfOwnBase(baseRes, docs.own, upRes, allowed)
		if err != nil {
			return nil, nil, err
		}
	}

	v := mergeViews{
		base:    baseRes,
		cur:     curRes,
		upload:  upRes,
		allowed: allowed,
		changed: map[string]struct{}{},
		merged:  make(map[string]map[string]any, len(curRes)),
		again:   docs.own != nil,
	}
	maps.Copy(v.merged, curRes)
	if mergeErr := v.mergeAll(); mergeErr != nil {
		return nil, nil, mergeErr
	}

	merged, err := cloneObject(curDoc)
	if err != nil {
		return nil, nil, err
	}
	curSerial, err := stateSerial(curDoc)
	if err != nil {
		return nil, nil, err
	}
	merged[resourcesMemberName] = orderedResources(curDoc, uploadDoc, v.merged)
	merged[stateKeySerial] = json.Number(strconv.FormatInt(curSerial+1, 10))
	return merged, v.changed, nil
}

func cloneObject(obj map[string]any) (map[string]any, error) {
	b, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("%w: copy state object: %w", errBadState, err)
	}
	var out map[string]any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&out); err != nil {
		return nil, fmt.Errorf("%w: copy state object: %w", errBadState, err)
	}
	if out == nil {
		return nil, fmt.Errorf("%w: copy state object: not an object", errBadState)
	}
	return out, nil
}

func (s *Service) claimForJob(ctx context.Context, ws ID, jobID string) (Claim, bool, error) {
	claims, err := s.claims.ListClaims(ctx, ws)
	if err != nil {
		return Claim{}, false, fmt.Errorf("list claims of %s: %w", ws, err)
	}
	var (
		found bool
		out   Claim
	)
	for i := range claims {
		c := claims[i]
		// ListClaims returns the claims of ws only. A claim that names another
		// workspace is a store row that breaks that rule. It is not a claim of
		// this workspace, so it is not a match, and the version takes the plain
		// path as for a job with no claim.
		if c.JobID != jobID || c.WorkspaceID != ws {
			continue
		}
		if c.State == ClaimRefused {
			continue
		}
		if c.State != ClaimAccepted && c.State != ClaimEnded {
			continue
		}
		// ListClaims returns the claims in accept order, oldest first, so
		// the last match is the newest claim.
		out = c
		found = true
	}
	return out, found, nil
}

// wrapperHoldsLock reports whether the local wrapper holds an accepted claim
// on the workspace. A local run without the wrapper cannot merge while such
// a claim holds the whole unit.
func (s *Service) wrapperHoldsLock(ctx context.Context, wsID ID) (bool, error) {
	claims, err := s.claims.ListClaims(ctx, wsID)
	if err != nil {
		return false, fmt.Errorf("list claims of %s: %w", wsID, err)
	}
	now, err := s.leaseTime(ctx, claims...)
	if err != nil {
		return false, err
	}
	for i := range claims {
		if claims[i].JobID == "" && claims[i].State == ClaimAccepted && !claims[i].LeaseEnded(now) {
			return true, nil
		}
	}
	return false, nil
}

// refuseLocalRunDuringApply holds the whole-unit lock for a version that no
// job token declared, a local run without the wrapper, while the claim of a
// runner job on the workspace is live. Such a write would replace the state
// under a running apply.
func (s *Service) refuseLocalRunDuringApply(ctx context.Context, sv StateVersion) error {
	if s.claims == nil || sv.Origin.Job != "" {
		return nil
	}
	claims, err := s.claims.ListClaims(ctx, sv.Workspace)
	if err != nil {
		return fmt.Errorf("list claims of %s: %w", sv.Workspace, err)
	}
	now, err := s.leaseTime(ctx, claims...)
	if err != nil {
		return err
	}
	for i := range claims {
		c := &claims[i]
		if c.JobID == "" || c.WorkspaceID != sv.Workspace || c.State != ClaimAccepted || claimEnded(c, now) {
			continue
		}
		return &WholeUnitHeldError{Claim: c.ID, Job: c.JobID, Case: c.StrictCase}
	}
	return nil
}

func (s *Service) mergeWorkspace(ctx context.Context, wsID ID) (Workspace, namespace.Fence, error) {
	w, err := s.GetByID(ctx, wsID)
	if err != nil {
		return Workspace{}, namespace.Fence{}, err
	}
	fence, err := s.fence(ctx, w.Ref.Namespace)
	if err != nil {
		return Workspace{}, namespace.Fence{}, err
	}
	return w, fence, nil
}

// mergeClaimResolution is the claim that a merge commit observes.
type mergeClaimResolution struct {
	claim Claim
	base  StateVersion
	merge claimMerge
	found bool
}

func noMergeResolution() mergeClaimResolution {
	var emptyClaim Claim
	var emptyBase StateVersion
	var emptyMerge claimMerge
	return mergeClaimResolution{
		claim: emptyClaim,
		base:  emptyBase,
		merge: emptyMerge,
		found: false,
	}
}

// checkMergePreconditions refuses an ended claim and a wrapper lock, or
// reports that the version takes the plain path.
func (s *Service) checkMergePreconditions(
	ctx context.Context,
	sv StateVersion,
	claim Claim,
) error {
	now, err := s.leaseTime(ctx, claim)
	if err != nil {
		return err
	}
	if claimEnded(&claim, now) {
		return fmt.Errorf("%w: claim %s", ErrClaimEnded, claim.ID)
	}
	held, heldErr := s.wrapperHoldsLock(ctx, sv.Workspace)
	if heldErr != nil {
		return heldErr
	}
	if held {
		return fmt.Errorf("%w: local run without wrapper", ErrWholeUnitLocked)
	}
	return nil
}

// loadResolutionBase reads the base of the claim and builds the merge.
func (s *Service) loadResolutionBase(
	ctx context.Context,
	sv StateVersion,
	claim Claim,
) (StateVersion, claimMerge, error) {
	var none StateVersion
	base, baseErr := s.states.GetStateVersion(ctx, claim.Base)
	if baseErr != nil {
		if errors.Is(baseErr, ErrStateVersionNotFound) {
			return none, claimMerge{}, fmt.Errorf("%w: base %s", ErrBaseSuperseded, claim.Base)
		}
		return none, claimMerge{}, baseErr
	}
	now, err := s.leaseTime(ctx, claim)
	if err != nil {
		return none, claimMerge{}, err
	}
	cm, cmErr := newClaimMerge(claim, base, &sv, now)
	if cmErr != nil {
		return none, claimMerge{}, cmErr
	}
	return base, cm, nil
}

// checkMergeLiveness reads the claim of the stored job again. It reports
// whether the claim is still present. An ended claim, or an accepted claim
// whose lease ended, is a refusal with ErrClaimEnded.
func (s *Service) checkMergeLiveness(
	ctx context.Context,
	sv StateVersion,
) (bool, error) {
	live, liveFound, liveErr := s.claimForJob(ctx, sv.Workspace, sv.Origin.Job)
	if liveErr != nil {
		return false, liveErr
	}
	if !liveFound {
		return false, nil
	}
	now, err := s.leaseTime(ctx, live)
	if err != nil {
		return false, err
	}
	if claimEnded(&live, now) {
		return false, fmt.Errorf("%w: claim %s", ErrClaimEnded, live.ID)
	}
	return true, nil
}

// checkCommitLiveness reads the claim of the stored job right before the
// commit, and refuses with ErrClaimEnded when it is no longer live.
//
// Defense in depth: FinalizeStateVersionForClaim checks the claim again in the
// commit transaction. This read does not rely on that store check; it stays so
// that a store that skips the check still refuses a claim that ended before
// the commit.
func (s *Service) checkCommitLiveness(ctx context.Context, sv StateVersion) error {
	live, err := s.checkMergeLiveness(ctx, sv)
	if err != nil {
		return err
	}
	if !live {
		return fmt.Errorf("%w: the claim of job %s is gone", ErrClaimEnded, sv.Origin.Job)
	}
	return nil
}

// resolveMergeClaim finds the live claim of the stored job, or reports that
// the version takes the plain upload path. An ended claim and a wrapper lock
// are refusals, never the plain path.
func (s *Service) resolveMergeClaim(
	ctx context.Context,
	sv StateVersion,
) (mergeClaimResolution, error) {
	if s.claims == nil || sv.Origin.Job == "" {
		return noMergeResolution(), nil
	}
	claim, found, listErr := s.claimForJob(ctx, sv.Workspace, sv.Origin.Job)
	if listErr != nil {
		return noMergeResolution(), listErr
	}
	if !found || (sv.UnlockedWrite && claim.StrictCase != StrictWholeWorkspace) {
		return noMergeResolution(), nil
	}
	if preErr := s.checkMergePreconditions(ctx, sv, claim); preErr != nil {
		return noMergeResolution(), preErr
	}
	var base StateVersion
	var cm claimMerge
	// An upload under a claim of the whole workspace merges nothing, and its claim can
	// have no base.
	if claim.StrictCase != StrictWholeWorkspace {
		var baseErr error
		if base, cm, baseErr = s.loadResolutionBase(ctx, sv, claim); baseErr != nil {
			return noMergeResolution(), baseErr
		}
	}
	liveFound, liveErr := s.checkMergeLiveness(ctx, sv)
	if liveErr != nil {
		return noMergeResolution(), liveErr
	}
	// The first read found the claim of the job. A claim that is gone at the
	// second read ended in between: refuse, never fall back to the plain path.
	if !liveFound {
		return noMergeResolution(), fmt.Errorf("%w: the claim of job %s is gone", ErrClaimEnded, sv.Origin.Job)
	}
	return mergeClaimResolution{claim: claim, base: base, merge: cm, found: true}, nil
}

// readMergeUpload reads at most the state size limit of the request bytes,
// checks them against the declared MD5, and decodes the state object. A body
// over the limit is ErrTooLarge, as in Upload.
func (s *Service) readMergeUpload(
	ctx context.Context, sv StateVersion, content io.Reader,
) ([]byte, map[string]any, error) {
	data, readErr := io.ReadAll(io.LimitReader(content, s.maxState+1))
	if readErr != nil {
		return nil, nil, fmt.Errorf("read upload of %s: %w", sv.ID, readErr)
	}
	if int64(len(data)) > s.maxState {
		return nil, nil, errTooLargeBody("state", int64(len(data)), s.maxState)
	}
	if len(data) == 0 {
		return nil, nil, errBadState
	}
	uploadDigest := blob.DigestBytes(data)
	if uploadDigest.MD5 != sv.MD5 {
		return nil, nil, fmt.Errorf("%w: upload of %s", ErrChecksumMismatch, sv.ID)
	}
	uploadDoc, decodeErr := decodeStateObject(ctx, data)
	if ctxread.Ended(decodeErr) {
		// The read stopped because its context ended. The upload is not a
		// bad state.
		return nil, nil, fmt.Errorf("read upload of %s: %w", sv.ID, decodeErr)
	}
	if decodeErr != nil {
		return nil, nil, fmt.Errorf("%w: %w", errBadState, decodeErr)
	}
	return data, uploadDoc, nil
}

// mergeDocs are the base and current state documents of a merge. own is the
// document of the last version that this attempt of the job committed under the
// claim, or nil.
type mergeDocs struct {
	base map[string]any
	cur  map[string]any
	own  map[string]any
}

// loadMergeDocs reads the base and current state documents of a merge.
func (s *Service) loadMergeDocs(
	ctx context.Context,
	base, cur StateVersion,
) (mergeDocs, error) {
	baseDoc, baseErr := s.readStateDoc(ctx, base)
	if baseErr != nil {
		if errors.Is(baseErr, ErrStateVersionNotFound) {
			return mergeDocs{}, fmt.Errorf("%w: base %s", ErrBaseSuperseded, base.ID)
		}
		return mergeDocs{}, baseErr
	}
	curDoc, curErr := s.readStateDoc(ctx, cur)
	if curErr != nil {
		return mergeDocs{}, curErr
	}
	return mergeDocs{base: baseDoc, cur: curDoc, own: nil}, nil
}

const (
	metaKeyOutputs         = "outputs"
	metaKeyClientEncrypted = "ClientEncrypted"
)

// storedMerge is the stored form of a merged state.
type storedMerge struct {
	key    blob.Key
	digest blob.Digest
	meta   map[string]any
}

// storeMergedInput carries one merged-state write.
type storeMergedInput struct {
	workspace Workspace
	fence     namespace.Fence
	version   StateVersion
	merged    map[string]any
}

// storeMergedState writes the merged bytes under a new attempt key and
// reports the key, the digest, and the metadata of the merged document.
func (s *Service) storeMergedState(
	ctx context.Context,
	in *storeMergedInput,
) (storedMerge, error) {
	mergedBytes, marshalErr := json.Marshal(in.merged)
	if marshalErr != nil {
		return storedMerge{}, fmt.Errorf("marshal merged state: %w", marshalErr)
	}
	mergedDigest := blob.DigestBytes(mergedBytes)
	key, keyErr := s.blobs.attemptKey(in.workspace.NamespaceID, in.workspace.ID, in.version.ID)
	if keyErr != nil {
		return storedMerge{}, keyErr
	}
	if noteErr := s.noteAttempt(ctx, in.workspace, in.version.ID, key, in.fence); noteErr != nil {
		return storedMerge{}, noteErr
	}
	_, storeErr := s.store(ctx, storeInput{
		namespace:   in.workspace.Ref.Namespace,
		namespaceID: in.workspace.NamespaceID,
		workspace:   in.workspace.ID,
		version:     string(in.version.ID),
		key:         key,
		want:        mergedDigest.MD5,
		content:     bytes.NewReader(mergedBytes),
		unchecked:   false,
	})
	if storeErr != nil {
		return storedMerge{}, storeErr
	}
	meta, metaErr := readStateMeta(bytes.NewReader(mergedBytes), func(int) error { return nil })
	if metaErr != nil {
		return storedMerge{}, errors.Join(metaErr, s.deleteOnCleanup(ctx, in.workspace, key))
	}
	outputs, outputsErr := s.streamedOutputs(ctx, in.workspace, string(in.version.ID), meta)
	if outputsErr != nil {
		return storedMerge{}, errors.Join(outputsErr, s.deleteOnCleanup(ctx, in.workspace, key))
	}
	metaMap := map[string]any{metaKeyClientEncrypted: meta.ClientEncrypted, metaKeyOutputs: outputs.stored}
	return storedMerge{key: key, digest: mergedDigest, meta: metaMap}, nil
}

// finalizeMergedInput carries one merged finalize.
type finalizeMergedInput struct {
	workspace Workspace
	fence     namespace.Fence
	version   StateVersion
	current   StateVersion
	stored    storedMerge
	dataLen   int
	changed   map[string]struct{}
	claim     *Claim
}

// finalizeMergedVersion finalizes the merged version with the next serial and
// records the touched addresses. The version of a strict claim touches every
// address, because it commits its data resources and outputs too.
func (s *Service) finalizeMergedVersion(
	ctx context.Context,
	in *finalizeMergedInput,
) (StateVersion, error) {
	sv := in.version
	sv.Status = StatusFinalized
	sv.FinalizedAt = s.clock()
	// The receipt is the declared MD5 and the size of the request bytes. The
	// request check above refused bytes with another MD5. Copy it before MD5
	// and Size take the digest of the merged bytes.
	sv.Received = UploadReceipt{MD5: sv.MD5, Size: int64(in.dataLen)}
	sv.Size = in.stored.digest.Size
	sv.Content = in.stored.key
	if out, ok := in.stored.meta[metaKeyOutputs].([]byte); ok {
		sv.Outputs = out
	}
	if enc, ok := in.stored.meta[metaKeyClientEncrypted].(bool); ok {
		sv.ClientEncrypted = NewClientEncrypted(enc)
	}
	sv.Serial = in.current.Serial + 1
	sv.Lineage = in.current.Lineage
	sv.MD5 = in.stored.digest.MD5
	return s.commitForClaim(ctx, &claimCommit{
		workspace: in.workspace, fence: in.fence, version: sv,
		expect: in.current.ID, changed: in.changed, claim: in.claim,
	})
}

// claimCommit carries one finalize under a claim. version holds the key of its
// stored content, and expect is the current version that the caller read.
type claimCommit struct {
	workspace Workspace
	fence     namespace.Fence
	version   StateVersion
	expect    StateVersionID
	changed   map[string]struct{}
	claim     *Claim
}

// commitForClaim finalizes the version of in under its claim and records the touched
// addresses. A refusal deletes the stored content of the version.
func (s *Service) commitForClaim(ctx context.Context, in *claimCommit) (StateVersion, error) {
	sv := in.version
	// Defense in depth: NewServiceWithClaims sets the registry with the claim
	// store, and only a service with a claim store merges. This check does not
	// rely on NewServiceWithClaims; it stays so that a service built another
	// way never commits a merge that no registration reads.
	if s.registry == nil {
		missing := fmt.Errorf("%w: claim registry", ErrMissingDependency)
		return StateVersion{}, errors.Join(missing, s.deleteOnCleanup(ctx, in.workspace, sv.Content))
	}
	if liveErr := s.checkCommitLiveness(ctx, sv); liveErr != nil {
		return StateVersion{}, errors.Join(liveErr, s.deleteOnCleanup(ctx, in.workspace, sv.Content))
	}
	// The finalize is a compare-and-swap on the current version in the fenced
	// transaction: of two merges from the same current version, one commits.
	// The same transaction checks that the claim is still live, so a claim
	// that ends after the read above still stops the commit.
	//
	// The touch of the changed addresses commits with the version. A later claim
	// with an older base is then refused at its registration, before its apply
	// changes a resource. An upload that changes nothing after the last version of
	// the attempt has no touch: the touch of that version names the addresses.
	now, err := s.registry.readClock(ctx)
	if err != nil {
		return StateVersion{}, errors.Join(err, s.deleteOnCleanup(ctx, in.workspace, sv.Content))
	}
	commit := ClaimFinalize{
		Expect: in.expect, ClaimID: in.claim.ID, Now: now,
		Addresses: nil, AllAddresses: in.claim.StrictCase != StrictNone,
	}
	if !commit.AllAddresses {
		commit.Addresses = slices.Sorted(maps.Keys(in.changed))
	}
	if finalizeErr := s.states.FinalizeStateVersionForClaim(ctx, sv, in.fence, commit); finalizeErr != nil {
		return StateVersion{}, s.refusedCommit(ctx, in, finalizeErr)
	}
	return sv, nil
}

// refusedCommit returns the refusal of a merge whose finalize returned err. It
// deletes the merged blob when the store rejected the commit. It keeps the blob
// after any other error, because the commit may have landed.
func (s *Service) refusedCommit(ctx context.Context, in *claimCommit, err error) error {
	wrapped := fmt.Errorf("finalize state %s: %w", in.version.ID, err)
	_, staleClient := errors.AsType[*StaleClientSerialError](err)
	// A stale client serial is a replay under the claim, not a lost commit race,
	// so it keeps its own refusal. Any other stale serial is the merged serial,
	// the next one of the current version that the merge read, so it means that
	// another commit landed.
	staleMerge := in.claim.StrictCase != StrictWholeWorkspace && errors.Is(err, ErrStaleSerial)
	lost := !staleClient && (errors.Is(err, ErrConcurrentModification) || staleMerge)
	if lost {
		wrapped = fmt.Errorf("%w: another version committed after %s: %w", ErrInstanceConflict, in.expect, wrapped)
	}
	// Defense in depth: the merge reads the base before it stores the blob, and
	// refuses a missing one. ErrBaseSuperseded stays here so that a base that is
	// gone at the commit leaves no blob. It does not rely on that read.
	refused := lost || staleClient || errors.Is(err, ErrClaimEnded) || errors.Is(err, ErrBaseSuperseded)
	if !refused && !rejected(wrapped) {
		return wrapped
	}
	return errors.Join(wrapped, s.deleteOnCleanup(ctx, in.workspace, in.version.Content))
}

// MergeStateUpload merges the upload of a claim-bound version and gives every
// other version to Upload.
// It writes no audit entry for a refusal: the upload route that calls it audits each refusal.
func (s *Service) MergeStateUpload(
	ctx context.Context,
	id StateVersionID,
	tok token.Token,
	content io.Reader,
) (StateVersion, error) {
	unlock := s.lockKey("upload/" + id.String())
	defer unlock()

	sv, loadErr := s.states.GetStateVersion(ctx, id)
	if loadErr != nil {
		return StateVersion{}, fmt.Errorf("upload state %s: %w", id, loadErr)
	}
	if capErr := sv.checkUploadCapability(tok, s.clock()); capErr != nil {
		return StateVersion{}, capErr
	}
	if sv.retriedBy(tok) {
		return s.confirmRetry(sv, content)
	}
	if localErr := s.refuseLocalRunDuringApply(ctx, sv); localErr != nil {
		return StateVersion{}, localErr
	}
	resolution, resolveErr := s.resolveMergeClaim(ctx, sv)
	if resolveErr != nil {
		return StateVersion{}, resolveErr
	}
	if !resolution.found {
		// refuseLocalRunDuringApply refused an upload with no job already. Each
		// strict claim names a job: a claim store refuses to store or to read one
		// that does not, and the finalize refuses the upload if it meets one.
		if sv.Origin.Job != "" {
			heldErr := s.refuseDuringStrictClaim(ctx, sv.Workspace, sv.Origin.Job, sv.Attempt())
			if heldErr != nil {
				return StateVersion{}, heldErr
			}
		}
		// Reuse the version read under this stripe lock. Recheck expiry after
		// the claim lookup. The store still checks pending status at finalize.
		return s.uploadHeld(ctx, sv, tok, content)
	}
	if resolution.claim.StrictCase == StrictWholeWorkspace {
		return s.uploadWhole(ctx, sv, &resolution.claim, content)
	}
	return s.mergeClaimUpload(ctx, sv, &resolution, content)
}

// mergeClaimUpload merges the upload of a claim-bound version into the
// current state and commits the result with the next serial.
func (s *Service) mergeClaimUpload(
	ctx context.Context,
	sv StateVersion,
	resolution *mergeClaimResolution,
	content io.Reader,
) (StateVersion, error) {
	if serialErr := resolution.checkUploadSerial(sv); serialErr != nil {
		return StateVersion{}, fmt.Errorf("upload state %s: %w", sv.ID, serialErr)
	}
	w, fence, wsErr := s.mergeWorkspace(ctx, sv.Workspace)
	if wsErr != nil {
		return StateVersion{}, wsErr
	}
	data, uploadDoc, readErr := s.readMergeUpload(ctx, sv, content)
	if readErr != nil {
		return StateVersion{}, readErr
	}
	// The upload URL names no job token, and the body can take longer than the job
	// may write. So the job that declared the version is read after the body.
	if jobErr := s.checkUploadJob(WithJob(ctx, sv.Origin.Job), w, &sv); jobErr != nil {
		return StateVersion{}, fmt.Errorf("upload state %s: %w", sv.ID, jobErr)
	}
	if declaredErr := checkDeclaredSerial(sv, uploadDoc); declaredErr != nil {
		return StateVersion{}, fmt.Errorf("upload state %s: %w", sv.ID, declaredErr)
	}
	cur, curErr := s.mergeCurrent(ctx, sv)
	if curErr != nil {
		return StateVersion{}, curErr
	}
	merged, changed, mergeErr := s.computeMerge(ctx, sv, resolution, cur, uploadDoc)
	if mergeErr != nil {
		return StateVersion{}, mergeErr
	}
	stored, storeErr := s.storeMergedState(ctx, &storeMergedInput{
		workspace: w, fence: fence, version: sv, merged: merged,
	})
	if storeErr != nil {
		return StateVersion{}, storeErr
	}
	return s.finalizeMergedVersion(ctx, &finalizeMergedInput{
		workspace: w, fence: fence, version: sv, current: cur,
		stored: stored, dataLen: len(data), changed: changed, claim: &resolution.claim,
	})
}

// mergeCurrent returns the current version that the merge commits from. A
// commit that landed after the create of sv does not refuse the merge: the
// per-instance check against the base decides an overlap. The commit is a
// compare-and-swap on this current version in its transaction, so a commit
// that lands between this read and the commit refuses the merge.
func (s *Service) mergeCurrent(ctx context.Context, sv StateVersion) (StateVersion, error) {
	return s.Current(ctx, sv.Workspace)
}

// computeMerge reads the base and the current state and merges the upload
// into the current state.
func (s *Service) computeMerge(
	ctx context.Context,
	sv StateVersion,
	resolution *mergeClaimResolution,
	cur StateVersion,
	uploadDoc map[string]any,
) (map[string]any, map[string]struct{}, error) {
	strict := resolution.claim.StrictCase != StrictNone
	if strict {
		if err := checkStrictCurrent(&resolution.claim, &cur); err != nil {
			return nil, nil, err
		}
	}
	docs, docsErr := s.loadMergeDocs(ctx, resolution.base, cur)
	if docsErr != nil {
		return nil, nil, docsErr
	}
	if strict {
		return strictDocument(resolution.merge, docs, uploadDoc)
	}
	docs.own, docsErr = s.ownDocument(ctx, &sv, &resolution.claim)
	if docsErr != nil {
		return nil, nil, docsErr
	}
	return mergeClaimState(resolution.merge, docs, uploadDoc, mergeStrictOptions{forced: sv.Force})
}

// UploadActor identifies the holder of a state upload for the audit log.
type UploadActor struct {
	Workspace ID
	Holder    string
	Job       string
}

// UploadActor reads the workspace, holder and job for the audit of a verified
// upload. A pending version has no readable state. Missing versions return
// ErrStateVersionNotFound.
func (s *Service) UploadActor(ctx context.Context, id StateVersionID) (UploadActor, error) {
	sv, err := s.states.GetStateVersion(ctx, id)
	if err != nil {
		return UploadActor{}, fmt.Errorf("read upload holder: %w", err)
	}
	return UploadActor{Workspace: sv.Workspace, Holder: sv.Holder, Job: sv.Origin.Job}, nil
}
