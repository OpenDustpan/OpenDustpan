package service_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/service"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/registry"
)

// The waits of the cases. The short wait ends a publish that must be refused.
// The long wait is never reached: a delete ends before it.
const (
	shortPublishWait = 10 * time.Millisecond
	longPublishWait  = time.Minute
	blobDeleting     = "blob-deleting"
)

// publishFlow is one of the three publishes of the registry. prepare stages the
// files and returns the publish of them, which a test can call again, and the
// content hash of one of the files.
type publishFlow struct {
	name    string
	prepare func(t *testing.T, e *env) (publish func(ctx context.Context) error, hash string)
}

func publishFlows() []publishFlow {
	return []publishFlow{
		{"provider", func(t *testing.T, e *env) (func(context.Context) error, string) {
			t.Helper()

			sg := newSigner(t)
			e.trust(t, acme, sg)
			set := buildSet(t, sg, refusedName, refusedVersion, "linux_amd64")
			req := e.stage(t, acme, set)

			return func(ctx context.Context) error {
				_, err := e.svc.Publish(ctx, e.caller, req)

				return err
			}, hashOf(set.archives[set.order[0]])
		}},
		{"module", func(t *testing.T, e *env) (func(context.Context) error, string) {
			t.Helper()

			data := moduleTarGz(t, "one")

			staged, err := e.svc.Stage(t.Context(), e.caller, acme, bytes.NewReader(data))
			if err != nil {
				t.Fatalf("Stage: %v", err)
			}

			return func(ctx context.Context) error {
				_, err := e.svc.PublishModule(ctx, e.caller, service.ModulePublishRequest{
					NamespaceID: "",
					Namespace:   acme, Name: "vpc", System: "aws", Version: refusedVersion, Upload: staged.Token,
				})

				return err
			}, hashOf(data)
		}},
		{"plugin", func(t *testing.T, e *env) (func(context.Context) error, string) {
			t.Helper()

			sg := newSigner(t)
			e.trust(t, acme, sg)
			set := pubBuildSet(t, sg, pubLinux)
			req := pubStage(t, e, set)

			return func(ctx context.Context) error {
				_, err := e.svc.PublishPlugin(ctx, e.caller, req)

				return err
			}, hashOf(set.archives[set.order[0]])
		}},
	}
}

// eachFlow runs test for each publish.
func eachFlow(
	t *testing.T, test func(t *testing.T, e *env, publish func(ctx context.Context) error, hash string),
) {
	t.Helper()

	for _, flow := range publishFlows() {
		t.Run(flow.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, false)
			publish, hash := flow.prepare(t, e)
			test(t, e, publish, hash)
		})
	}
}

// deleteOf returns the delete of a content blob of acme under a live claim.
func (e *env) deleteOf(t *testing.T, hash string) registry.BlobDelete {
	t.Helper()

	key, err := registry.BlobKey(e.ids[acme], hash)
	if err != nil {
		t.Fatalf("content key: %v", err)
	}

	sweep, err := registry.ParseSweepKey(e.ids[acme], key)
	if err != nil {
		t.Fatalf("sweep key: %v", err)
	}

	return registry.NewBlobDelete(sweep, durable.Claim{
		Operation: "op-sweep", Owner: "one", Token: 1, ExpiresAt: e.now.Add(time.Hour),
	})
}

func (e *env) fence() namespace.Fence { return namespaceOf(acme, e.ids[acme], e.now).Fence() }

func (e *env) takeDelete(ctx context.Context, d registry.BlobDelete) error {
	return e.store.TakeBlobDelete(ctx, d, e.fence(), storedEntry())
}

// deniedReasons returns the reasons of the denied entries of the namespace log.
func deniedReasons(e *env) []string {
	var out []string

	all := auditEntries(e)
	for i := range all {
		if all[i].Outcome == audit.OutcomeDenied {
			out = append(out, all[i].Reason)
		}
	}

	return out
}

// TestPublishDuringDeleteKeepsStagedFiles proves that a publish of content that
// the registry sweep deletes now writes no content key, records the refusal,
// and keeps the staged files: the same request succeeds after the delete.
func TestPublishDuringDeleteKeepsStagedFiles(t *testing.T) {
	t.Parallel()

	eachFlow(t, func(t *testing.T, e *env, publish func(ctx context.Context) error, hash string) {
		t.Helper()

		e.svc.SetPublishWait(shortPublishWait)

		d := e.deleteOf(t, hash)
		if err := e.takeDelete(t.Context(), d); err != nil {
			t.Fatalf("TakeBlobDelete: %v", err)
		}

		if err := publish(t.Context()); !errors.Is(err, registry.ErrBlobDeleting) {
			t.Fatalf("publish during a delete = %v, want ErrBlobDeleting", err)
		}

		if got := deniedReasons(e); !slices.Equal(got, []string{blobDeleting}) {
			t.Fatalf("reasons of the denied entries = %v, want one %s", got, blobDeleting)
		}

		if keys := e.listing(t, e.ids[acme], "sha256/"); len(keys) != 0 {
			t.Fatalf("content keys = %v, want none", keys)
		}

		if err := e.store.EndBlobDelete(t.Context(), d, e.fence()); err != nil {
			t.Fatalf("EndBlobDelete: %v", err)
		}

		if err := publish(t.Context()); err != nil {
			t.Fatalf("the same publish after the delete = %v, want nil", err)
		}

		if keys := e.listing(t, e.ids[acme], "staging/"); len(keys) != 0 {
			t.Fatalf("staged keys after the publish = %v, want none", keys)
		}
	})
}

// TestPublishWaitsForDelete proves that a publish waits for a delete that ends:
// the delete ends after the store refused the first hold of the publish.
func TestPublishWaitsForDelete(t *testing.T) {
	t.Parallel()

	eachFlow(t, func(t *testing.T, e *env, publish func(ctx context.Context) error, hash string) {
		t.Helper()

		e.svc.SetPublishWait(longPublishWait)

		d := e.deleteOf(t, hash)
		if err := e.takeDelete(t.Context(), d); err != nil {
			t.Fatalf("TakeBlobDelete: %v", err)
		}

		refusals := 0
		e.store.afterHold = func(err error) {
			if err == nil {
				return
			}

			refusals++

			if endErr := e.store.EndBlobDelete(t.Context(), d, e.fence()); endErr != nil {
				t.Errorf("EndBlobDelete: %v", endErr)
			}
		}

		if err := publish(t.Context()); err != nil {
			t.Fatalf("publish after the end of the delete = %v, want nil", err)
		}

		if refusals != 1 {
			t.Fatalf("%d refused holds, want 1", refusals)
		}
	})
}

// TestPublishWaitEndsWithRequest proves that the end of the request ends the
// wait of its publish.
func TestPublishWaitEndsWithRequest(t *testing.T) {
	t.Parallel()

	e := newEnv(t, false)
	e.svc.SetPublishWait(longPublishWait)

	publish, hash := publishFlows()[0].prepare(t, e)
	if err := e.takeDelete(t.Context(), e.deleteOf(t, hash)); err != nil {
		t.Fatalf("TakeBlobDelete: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	e.store.afterHold = func(error) { cancel() }

	if err := publish(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("publish of a request that ended = %v, want Canceled", err)
	}
}

// TestPublishHoldsBlobsWhileItStores sends a delete at each point of a publish
// where the content blob can exist and no release names it: before the write of
// the content key, and before the write of the release. Each delete is refused.
// After the publish the release names the blob, so a delete is refused too.
func TestPublishHoldsBlobsWhileItStores(t *testing.T) {
	t.Parallel()

	eachFlow(t, func(t *testing.T, e *env, publish func(ctx context.Context) error, hash string) {
		t.Helper()

		tries := 0
		refused := func() {
			tries++

			if err := e.takeDelete(t.Context(), e.deleteOf(t, hash)); !errors.Is(err, registry.ErrBlobInUse) {
				t.Errorf("delete %d during a publish = %v, want ErrBlobInUse", tries, err)
			}
		}

		blobs, ok := e.blobs.(*flipBlobs)
		if !ok {
			t.Fatalf("the blob store is a %T", e.blobs)
		}

		blobs.beforePut = func(key blob.Key) {
			if strings.HasSuffix(key.String(), "/sha256/"+hash) {
				refused()
			}
		}
		e.store.beforeCommit = refused

		if err := publish(t.Context()); err != nil {
			t.Fatalf("publish: %v", err)
		}

		if tries != 2 {
			t.Fatalf("%d deletes during the publish, want 2", tries)
		}

		refused()
	})
}

// TestPublishWithEndedHoldStoresNothing proves that a publish that took longer
// than its hold stores no release, records the refusal and keeps the staged
// files for the next try.
func TestPublishWithEndedHoldStoresNothing(t *testing.T) {
	t.Parallel()

	eachFlow(t, func(t *testing.T, e *env, publish func(ctx context.Context) error, _ string) {
		t.Helper()

		e.store.beforeCommit = e.store.Expire

		if err := publish(t.Context()); !errors.Is(err, registry.ErrHoldEnded) {
			t.Fatalf("publish with an ended hold = %v, want ErrHoldEnded", err)
		}

		if n := len(e.store.releases); n != 0 {
			t.Fatalf("%d releases, want none", n)
		}

		if got := deniedReasons(e); !slices.Equal(got, []string{"hold-ended"}) {
			t.Fatalf("reasons of the denied entries = %v, want one hold-ended", got)
		}

		e.store.beforeCommit = nil

		if err := publish(t.Context()); err != nil {
			t.Fatalf("the same publish again = %v, want nil", err)
		}
	})
}

// TestFailedPublishEndsItsHold proves that a publish that fails in the copy and
// a publish that fails in the store leave no hold: the sweep can delete the
// blob at once.
func TestFailedPublishEndsItsHold(t *testing.T) {
	t.Parallel()

	eachFlow(t, func(t *testing.T, e *env, publish func(ctx context.Context) error, hash string) {
		t.Helper()

		e.store.publishErr = registry.ErrVersionExists

		if err := publish(t.Context()); !errors.Is(err, registry.ErrVersionExists) {
			t.Fatalf("publish = %v, want ErrVersionExists", err)
		}

		if err := e.takeDelete(t.Context(), e.deleteOf(t, hash)); err != nil {
			t.Fatalf("delete after a failed store write = %v, want nil", err)
		}
	})

	t.Run("a failed copy", func(t *testing.T) {
		t.Parallel()

		// The second read of a staged file gives other bytes, so the copy fails.
		e := newEnv(t, true)

		publish, hash := publishFlows()[0].prepare(t, e)
		if err := publish(t.Context()); !errors.Is(err, service.ErrIntegrity) {
			t.Fatalf("publish = %v, want ErrIntegrity", err)
		}

		if err := e.takeDelete(t.Context(), e.deleteOf(t, hash)); err != nil {
			t.Fatalf("delete after a failed copy = %v, want nil", err)
		}
	})
}

// TestCanceledPublishEndsItsHold proves that a publish whose request ends during
// the copy leaves no hold: the end of the hold does not use the context of the
// request.
func TestCanceledPublishEndsItsHold(t *testing.T) {
	t.Parallel()

	eachFlow(t, func(t *testing.T, e *env, publish func(ctx context.Context) error, hash string) {
		t.Helper()

		blobs, ok := e.blobs.(*flipBlobs)
		if !ok {
			t.Fatalf("the blob store is a %T", e.blobs)
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		blobs.beforePut = func(key blob.Key) {
			if strings.HasSuffix(key.String(), "/sha256/"+hash) {
				cancel()
			}
		}

		// The plugin publish hides the cause of an internal error.
		err := publish(ctx)
		if !errors.Is(err, context.Canceled) && !errors.Is(err, service.ErrPublishFailed) {
			t.Fatalf("publish of a request that ended = %v, want Canceled or ErrPublishFailed", err)
		}

		if err := e.takeDelete(t.Context(), e.deleteOf(t, hash)); err != nil {
			t.Fatalf("delete after a canceled publish = %v, want nil", err)
		}
	})
}
