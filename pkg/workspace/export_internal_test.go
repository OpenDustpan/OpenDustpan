package workspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// The reveal lookup over bytes and over an opener, and the masked set, for
// the tests of this package. Production code reveals through RevealVersion
// and reads the masked set through the masked read.

// StateOpener is stateOpener for the tests.
type StateOpener = stateOpener

// RevealValueFromOpener is revealFromOpener for the tests.
func RevealValueFromOpener(open StateOpener, marks SensitiveMarks, path string) (any, []string, error) {
	return revealFromOpener(context.Background(), open, marks, path)
}

// RevealValueFromOpenerContext is revealFromOpener with the context of the
// test.
func RevealValueFromOpenerContext(
	ctx context.Context, open StateOpener, marks SensitiveMarks, path string,
) (any, []string, error) {
	return revealFromOpener(ctx, open, marks, path)
}

// RevealValue returns the plain value at path of state, and the masked set
// holding the path. The path must be in the masked set, else it fails with
// ErrResourceNotFound, so a caller cannot probe paths. A state the client
// encrypted fails with ErrClientEncrypted. It streams the state to the path
// and keeps no more than one resource instance in memory.
func RevealValue(state []byte, marks SensitiveMarks, path string) (any, []string, error) {
	return revealFromOpener(context.Background(), func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(state)), nil
	}, marks, path)
}

// MaskedPaths returns the masked set of state: the value path of each marker
// of every resource instance, masked with marks. With no kept marks for the
// version, every attribute value is a marker.
func MaskedPaths(state []byte, marks SensitiveMarks) ([]string, error) {
	doc, err := decodeBoundedState(context.Background(), state)
	if err != nil {
		return nil, err
	}

	entries, _ := tofuStateResources(doc)

	var masked []string

	work := newMaskWork(nil)
	ctx := context.Background()

	for _, entry := range entries {
		for i, instance := range tofuInstances(entry.obj) {
			site := instanceSite{resource: entry.index, position: i, address: tofuInstanceAddress(entry.obj, instance)}

			_, paths, err := maskTofuInstance(ctx, work, instance, site, marks)
			if err != nil {
				return nil, err
			}

			masked = append(masked, paths...)
		}
	}

	if masked == nil {
		masked = []string{}
	}

	return masked, nil
}

// InstanceWorkBound runs the work scan of a masked read over one instance, so
// the external tests reach it without a state.
func InstanceWorkBound(instance map[string]any, resource, position int) error {
	return checkInstanceWork(context.Background(), newMaskWork(nil), instance, resource, position)
}

// InstancesWorkBound runs the work scan over each instance with one budget,
// as a masked read of a resource does.
func InstancesWorkBound(instances []map[string]any, resource int) error {
	ctx := context.Background()
	work := newMaskWork(nil)

	for position, instance := range instances {
		if err := checkInstanceWork(ctx, work, instance, resource, position); err != nil {
			return err
		}
	}

	return nil
}

// MaskInstanceForTest runs maskTofuInstance for the tests.
func MaskInstanceForTest(
	ctx context.Context, instance map[string]any, address string, marks SensitiveMarks,
) (any, []string, error) {
	site := instanceSite{resource: 0, position: 0, address: address}

	return maskTofuInstance(ctx, newMaskWork(nil), instance, site, marks)
}

// DecodeForTest decodes a JSON text with no bound check, so a test hands the
// walk a document that the decoder of the reads would refuse.
func DecodeForTest(text string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()

	var doc any

	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}

	return doc, nil
}

// MaskWork is the count of work units of one maskTofuInstance call.
type MaskWork struct {
	// Pointers is the count of sensitive pointers that the mask pass visited.
	Pointers int
	// RouteSteps is the count of tokens that the applied-route lookups compared.
	RouteSteps int
	// ResolveSteps is the count of tokens that the pointer resolution walked.
	ResolveSteps int
	// Digests is the count of values that the secret index digested.
	Digests int
	// Comparisons is the count of deep equality checks of the duplicate pass.
	Comparisons int
}

// MaskResult is the result of MaskInstanceWorkForTest.
type MaskResult struct {
	// Attributes are the masked attributes.
	Attributes any
	// Masked holds each marker path.
	Masked []string
	// Work holds the work counts of the call.
	Work MaskWork
}

// MaskInstanceWorkForTest runs maskTofuInstance and returns its work counts.
func MaskInstanceWorkForTest(
	ctx context.Context, instance map[string]any, address string, marks SensitiveMarks,
) (MaskResult, error) {
	return maskWorkProbed(ctx, instance, address, marks, false)
}

// MaskInstanceWithOneDigestForTest runs maskTofuInstance with an index that
// gives every value one digest, so only the equality check can tell a
// duplicate from a collision.
func MaskInstanceWithOneDigestForTest(
	ctx context.Context, instance map[string]any, address string, marks SensitiveMarks,
) (any, []string, error) {
	result, err := maskWorkProbed(ctx, instance, address, marks, true)

	return result.Attributes, result.Masked, err
}

func maskWorkProbed(
	ctx context.Context, instance map[string]any, address string, marks SensitiveMarks, oneDigest bool,
) (MaskResult, error) {
	probe := &maskProbe{oneDigest: oneDigest, pointers: 0, routeSteps: 0, resolveSteps: 0, digests: 0, comparisons: 0}

	attributes, masked, err := maskTofuInstance(
		ctx, newMaskWork(probe), instance, instanceSite{resource: 0, position: 0, address: address}, marks,
	)

	return MaskResult{
		Attributes: attributes,
		Masked:     masked,
		Work: MaskWork{
			Pointers:     probe.pointers,
			RouteSteps:   probe.routeSteps,
			ResolveSteps: probe.resolveSteps,
			Digests:      probe.digests,
			Comparisons:  probe.comparisons,
		},
	}, err
}

// MaxMaskWorkBytesForTest is the budget of one masked read.
const MaxMaskWorkBytesForTest = maxMaskWorkBytes

// MaskStepCostForTest is the fixed cost of one resolved token, besides its length.
const MaskStepCostForTest = maskStepCost

// ResolvePointerWithSpentForTest resolves tokens under node with a budget that
// has already spent the given bytes, and returns the error of the resolution.
func ResolvePointerWithSpentForTest(node any, tokens []string, spent int) error {
	work := newMaskWork(nil)
	work.budget.spent = spent

	_, err := routeTokens(work, node, tokens)

	return err
}

// IsMarkBoundForTest reports whether err is a refusal of a sensitive mark that
// the server cannot find with one rule, or of a mark longer than the depth
// limit. A depth or size refusal is not.
func IsMarkBoundForTest(err error) bool {
	var bound *stateBoundError

	return errors.As(err, &bound)
}

// MaskedReadPaths returns the masked set of state as the masked read builds
// it, with the checks of the read before the masking: the encrypted state, the
// shapes, and the work scan. It is MaskedPaths with those checks, for the
// tests of the masked read.
func MaskedReadPaths(state []byte, marks SensitiveMarks) ([]string, error) {
	return maskedResourcePaths(context.Background(), state, marks)
}

// MaskedReadPathsContext is MaskedReadPaths under the context of the test.
func MaskedReadPathsContext(ctx context.Context, state []byte, marks SensitiveMarks) ([]string, error) {
	return maskedResourcePaths(ctx, state, marks)
}

// MaskedStateAndOutputPaths is maskedStatePaths for the tests: the resource
// markers and the sensitive outputs of state, under the bounds of the read.
func MaskedStateAndOutputPaths(ctx context.Context, state []byte, marks SensitiveMarks) ([]string, error) {
	return maskedStatePaths(ctx, state, marks)
}

// MaskedCursorSpec names what a test cursor of the masked read binds.
type MaskedCursorSpec struct {
	Unit    string
	Version string
	Subject string
	Offset  int
	At      time.Time
}

// NewTestCursor makes a cursor of the masked read for the tests, signed with
// key and bound as spec says.
func NewTestCursor(key []byte, spec MaskedCursorSpec) (string, error) {
	return mintMaskedCursor(
		key, maskedBinding{Unit: spec.Unit, Version: spec.Version, Subject: spec.Subject}, spec.Offset, spec.At,
	)
}

// NewTestSignedCursor returns a cursor of the masked read over an arbitrary
// payload, signed with key, so a test reaches the checks after the signature.
func NewTestSignedCursor(key, payload []byte) string {
	return base64.RawURLEncoding.EncodeToString(payload) + "." +
		base64.RawURLEncoding.EncodeToString(signMaskedCursor(key, payload))
}

// LoadMaskedChunks is readMaskedChunks for the tests.
func LoadMaskedChunks(ctx context.Context, r io.Reader) ([]byte, error) {
	return readMaskedChunks(ctx, r)
}

// MaskedChunkBytes is the chunk size of the masked read, for the tests.
const MaskedChunkBytes = maskedChunkBytes

// MaskedMaxVersionBytes is the size limit of the masked read, for the tests.
const MaskedMaxVersionBytes = maskedMaxVersionBytes

// MaskedMaxCursorBytes is the length limit of a cursor, for the tests.
const MaskedMaxCursorBytes = maskedMaxCursorBytes

// MaskedPageMarkers is the size of a page of the masked read, for the tests.
const MaskedPageMarkers = maskedPageMarkers

// DropClaimRegistryForTest removes the claim registry of s and keeps its claim
// store, as a service built another way than NewServiceWithClaims would. The
// tests call it to reach the registry check of the merge commit.
func DropClaimRegistryForTest(s *Service) {
	s.registry = nil
}

// NewClaimMergeForTest runs newClaimMerge on a claim, a base and a version that
// claimForJob did not select, so a test reaches each guard of newClaimMerge.
func NewClaimMergeForTest(c Claim, base, sv StateVersion, now time.Time) error {
	_, err := newClaimMerge(c, base, &sv, now)

	return err
}

// MaskedPageAt answers the page of paths that starts at offset, as the masked
// read does after the cursor check. The tests call it with an offset that a
// signed cursor never holds, to reach the guard against a negative offset.
func MaskedPageAt(key []byte, paths []string, offset int) (MaskedPage, error) {
	return maskedPageOf(paths, offset, key, maskedBinding{Unit: "", Version: "sv-1", Subject: ""}, time.Unix(0, 0))
}

// CountRemaining is countInstances for the tests.
func CountRemaining(state []byte) (int64, error) { return countInstances(state) }

// BuildFenceForTest builds the candidate only. It writes no version.
func BuildFenceForTest(
	ctx context.Context, s *Service, w Workspace, cur StateVersion, by string,
) (StateVersion, []byte, error) {
	return s.buildFence(ctx, w, cur, by)
}

// StageFenceForTest uploads a pending fence without publishing it.
func (s *Service) StageFenceForTest(
	ctx context.Context, w Workspace, cur StateVersion, by string, fence namespace.Fence,
) (StateVersion, error) {
	return s.stageFence(ctx, w, cur, by, fence)
}

// CommitFenceForTest lets tests simulate transaction outcomes after staging.
func (s *Service) CommitFenceForTest(
	ctx context.Context, w Workspace, cur StateVersion, fence namespace.Fence,
	commit func(context.Context, Workspace, StateVersion, StateVersionID, namespace.Fence) (bool, error),
) error {
	return s.commitFence(ctx, w, cur, fencePlan{by: "admin", fence: fence, commit: commit})
}

// SetStatesForTest substitutes a state adapter on an isolated service.
func (s *Service) SetStatesForTest(states StateStore) { s.states = states }
