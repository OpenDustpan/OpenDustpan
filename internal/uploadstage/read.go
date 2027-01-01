// Package uploadstage checks the stored bytes of a plan upload before
// verification of its contents. It grants no right to publish or apply it.
package uploadstage

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// uploadTool is the only tool whose plans can be uploaded.
const uploadTool = "opentofu"

var (
	// ErrInvalid reports a missing attempt or an invalid plaintext size.
	ErrInvalid = errors.New("invalid staged plan")
	// ErrMismatch reports a different plaintext length or digest.
	ErrMismatch = errors.New("staged plan mismatch")
	// ErrRead hides storage identifiers and dependency errors.
	ErrRead = errors.New("cannot read staged plan")
)

// Measurement describes the plaintext sent to one sealing writer.
type Measurement struct {
	Size   int64
	SHA256 [sha256.Size]byte
}

// Defense in depth: the reader of the request must limit each part too. This
// check does not rely on that, and it bounds the read in measure.
func (m Measurement) valid() bool {
	return m.Size > 0 && m.Size <= job.MaxPlanPart
}

// Attempt binds both objects to one fresh plan item. Only NewAttempt
// chooses keys. There is no constructor from a request or a stored row.
type Attempt struct {
	store          *blob.Scoped
	id             namespace.ID
	fence          namespace.Fence
	ref            secret.ItemRef
	display, apply blob.Key
}

// NewAttempt assigns names for an already authorized unit. The caller must
// record them durably before writing and create one item key for Ref.
func NewAttempt(store blob.Store, ns namespace.Namespace, unit history.Unit) (Attempt, error) {
	// Defense in depth: the caller must resolve the unit in its namespace and
	// refuse another tool, and KeyRef checks the unit ID too. This check does
	// not rely on either.
	if unit.Namespace != ns.Name || unit.Tool != uploadTool || unit.Validate() != nil {
		return Attempt{}, ErrInvalid
	}

	scoped, err := blob.NewScoped(store, ns.ID)
	if err != nil {
		return Attempt{}, ErrInvalid
	}

	item := history.ItemRef{Unit: unit, Kind: secret.ItemKindPlan, Item: ident.NewID("upload-")}
	// Defense in depth: the unit is valid and the item ID is new, so the next
	// three calls must not fail. Each error still refuses the attempt, because
	// the rules for a reference or a key can change.
	ref, err := item.KeyRef()
	if err != nil {
		return Attempt{}, ErrInvalid
	}

	prefix := "upload/" + item.Item + "/"
	display, err := scoped.Key(prefix + string(job.OutputPlanDisplay))
	if err != nil {
		return Attempt{}, ErrInvalid
	}

	apply, err := scoped.Key(prefix + string(job.OutputPlanApply))
	if err != nil {
		return Attempt{}, ErrInvalid
	}

	return Attempt{store: scoped, id: ns.ID, fence: ns.Fence(), ref: ref, display: display, apply: apply}, nil
}

// Ref returns the shared item key reference.
func (a Attempt) Ref() secret.ItemRef { return a.ref }

// DisplayKey identifies the display object. Use its full string as the sealing binding.
func (a Attempt) DisplayKey() blob.Key { return a.display }

// ApplyKey identifies the secret saved plan. Use its full string as the sealing binding.
func (a Attempt) ApplyKey() blob.Key { return a.apply }

// Part binds one verified plaintext to its stored object. The MD5 in Stored
// detects backup copy errors. Only the plaintext SHA-256 identifies the content.
type Part struct {
	Key    blob.Key
	Plain  Measurement
	Stored blob.Digest
}

// Parts names the display and saved plan of one upload.
type Parts struct {
	Display Part
	Apply   Part
}

// VerifiedParts keeps the pair together after both reads. It proves neither
// the plan mode nor that the display describes the saved plan.
type VerifiedParts struct {
	attempt Attempt
	parts   Parts
}

// For returns copies of the display and saved plan for the attempt that verified them.
// Defense in depth: the publication transaction must still check the live
// owner, fence and object identities. Do not mix evidence across attempts.
func (v VerifiedParts) For(a Attempt) (Parts, error) {
	if a.store == nil || v.attempt != a {
		return Parts{}, ErrInvalid
	}
	return v.parts, nil
}

// Verify returns both verified parts on success and a zero value on any
// failure. The caller checks actor and reservation ownership before this
// read and again at publication.
// It returns ErrInvalid for a bad size, ErrMismatch for other plaintext,
// namespace.ErrFenced for a namespace that changed or is gone, and ErrRead for
// each other failure and for a canceled context.
func (a Attempt) Verify(
	ctx context.Context,
	namespaces secret.NamespaceReader,
	sealer secret.ItemSealer,
	display, apply Measurement,
) (VerifiedParts, error) {
	if a.store == nil || !display.valid() || !apply.valid() {
		return VerifiedParts{}, ErrInvalid
	}

	if namespaces == nil || sealer == nil {
		return VerifiedParts{}, ErrRead
	}

	if fenceErr := a.checkNamespace(ctx, namespaces); fenceErr != nil {
		return VerifiedParts{}, fenceErr
	}

	displayDigest, err := a.check(ctx, sealer, a.display, display)
	if err != nil {
		return VerifiedParts{}, err
	}
	// Defense in depth: failover during either read invalidates the pair.
	// Stop before opening the saved plan or returning its hashes.
	if fenceErr := a.checkNamespace(ctx, namespaces); fenceErr != nil {
		return VerifiedParts{}, fenceErr
	}
	applyDigest, err := a.check(ctx, sealer, a.apply, apply)
	if err != nil {
		return VerifiedParts{}, err
	}
	if fenceErr := a.checkNamespace(ctx, namespaces); fenceErr != nil {
		return VerifiedParts{}, fenceErr
	}
	return VerifiedParts{
		attempt: a,
		parts: Parts{
			Display: Part{Key: a.display, Plain: display, Stored: displayDigest},
			Apply:   Part{Key: a.apply, Plain: apply, Stored: applyDigest},
		},
	}, nil
}

func (a Attempt) checkNamespace(ctx context.Context, namespaces secret.NamespaceReader) error {
	// Defense in depth: the publication must check the namespace and the fence
	// in its transaction too. This check does not replace that one. It stops
	// the read for a namespace that changed or is gone.
	ns, err := namespaces.GetNamespace(ctx, a.fence.Namespace)
	// A reader can return a namespace even if the request was canceled.
	if ctx.Err() != nil {
		return ErrRead
	}
	if errors.Is(err, namespace.ErrNotFound) {
		return namespace.ErrFenced
	}

	if err != nil {
		return ErrRead
	}

	if ns.ID != a.id || ns.Fence() != a.fence {
		return namespace.ErrFenced
	}

	return nil
}

func (a Attempt) check(
	ctx context.Context, sealer secret.ItemSealer, key blob.Key, want Measurement,
) (blob.Digest, error) {
	sealed, err := a.store.Get(ctx, key)
	if err != nil {
		return blob.Digest{}, ErrRead
	}

	source := &checkedSource{Reader: sealed, canceled: ctx.Err, failed: false, eof: false}
	measured := blob.NewDigestReader(source)
	err = a.measure(ctx, sealer, key, measured, want)
	// The source stops a canceled read early. The check here also refuses a
	// cancel that comes with the last bytes.
	if closeErr := sealed.Close(); closeErr != nil || source.failed || ctx.Err() != nil {
		return blob.Digest{}, ErrRead
	}
	if err != nil {
		return blob.Digest{}, err
	}
	// Defense in depth: the item sealer checks for trailing bytes. A
	// different opener that stops early must never yield a prefix digest.
	if !source.eof {
		return blob.Digest{}, ErrRead
	}
	return measured.Digest(), nil
}

// ReadFull in the unsealer can discard an error returned with a full
// buffer. Remember it even if the remaining ciphertext authenticates.
type checkedSource struct {
	io.Reader

	canceled func() error
	failed   bool
	eof      bool
}

func (s *checkedSource) Read(p []byte) (int, error) {
	if s.canceled() != nil {
		s.failed = true
		return 0, ErrRead
	}
	n, err := s.Reader.Read(p)
	if err == io.EOF {
		s.eof = true
		return n, io.EOF
	}
	if err != nil {
		s.failed = true
		return n, ErrRead
	}
	return n, nil
}

func (a Attempt) measure(
	ctx context.Context,
	sealer secret.ItemSealer,
	key blob.Key,
	source io.Reader,
	want Measurement,
) error {
	plain, err := sealer.OpenContent(ctx, a.ref, []byte(key.String()), source)
	if err != nil {
		return ErrRead
	}

	// The extra byte forces a read through the authenticated end marker
	// even when the expected prefix already has the right digest.
	sum := sha256.New()
	size, readErr := io.Copy(sum, io.LimitReader(plain, want.Size+1))
	plainErr := plain.Close()
	if readErr != nil || plainErr != nil {
		return ErrRead
	}

	// Defense in depth: the writer must measure the plaintext before it seals
	// it. This check reads what the store holds, and does not rely on the writer.
	if size != want.Size || [sha256.Size]byte(sum.Sum(nil)) != want.SHA256 {
		return ErrMismatch
	}

	return nil
}
