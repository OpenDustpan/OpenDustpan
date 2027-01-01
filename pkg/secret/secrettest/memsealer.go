package secrettest

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// MemorySealer is a secret.ItemSealer for the tests of other packages that
// use stores with no item key records. It keeps each item key in memory and
// seals content with AES-GCM, with the reference and the binding as the
// associated data, so a test can check that stored bytes hold no plaintext
// and that a payload of another item or binding does not open. It writes no
// blob, and its keys work without a record in a store. A store adapter runs
// secret.ItemKeySealer in its own suites.
type MemorySealer struct {
	keys map[secret.ItemRef]*memoryKey
	mu   sync.Mutex
}

// memoryKey is one item key of a MemorySealer.
type memoryKey struct {
	aead     cipher.AEAD
	record   secret.ItemKey
	shredded bool
}

var _ secret.ItemSealer = (*MemorySealer)(nil)

// NewMemorySealer returns an empty MemorySealer.
func NewMemorySealer() *MemorySealer {
	return &MemorySealer{keys: map[secret.ItemRef]*memoryKey{}, mu: sync.Mutex{}}
}

// PrepareItemKey implements secret.ItemSealer. It returns namespace.ErrFenced
// when ns is another namespace than the one of ref. The attempt starts now. A
// second prepare of one item returns the key of the first.
func (m *MemorySealer) PrepareItemKey(
	ctx context.Context, ref secret.ItemRef, ns namespace.Namespace,
) (secret.PreparedItemKey, error) {
	if ns.Name != ref.Scope.Namespace {
		return secret.PreparedItemKey{}, namespace.ErrFenced
	}

	rec, err := m.recordOf(ref)
	if err != nil {
		return secret.PreparedItemKey{}, err
	}

	return secret.NewPreparedItemKey(rec, rec.CreatedAt, secret.AttemptDeadline(ctx, rec.CreatedAt))
}

// DiscardItemKey implements secret.ItemSealer. The sealer writes no blob, so it
// does nothing.
func (m *MemorySealer) DiscardItemKey(context.Context, secret.PreparedItemKey) {}

// Shred marks the item key of ref as shredded. Seal and open then fail with
// secret.ErrShredded.
func (m *MemorySealer) Shred(ref secret.ItemRef) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if k, ok := m.keys[ref]; ok {
		k.shredded = true
	}
}

// Has reports whether the sealer holds an item key for ref.
func (m *MemorySealer) Has(ref secret.ItemRef) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	_, ok := m.keys[ref]

	return ok
}

// memoryAAD binds sealed content to its reference and its binding.
func memoryAAD(ref secret.ItemRef, binding []byte) []byte {
	return append([]byte(ref.String()+"\x00"), binding...)
}

// SealContent implements secret.ItemSealer.
func (m *MemorySealer) SealContent(
	_ context.Context, ref secret.ItemRef, binding []byte, r io.Reader,
) (io.Reader, error) {
	aead, err := m.key(ref)
	if err != nil {
		return nil, err
	}

	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read content: %w", err)
	}

	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("nonce: %w", err)
	}

	return bytes.NewReader(aead.Seal(nonce, nonce, plain, memoryAAD(ref, binding))), nil
}

// SealPreparedContent implements secret.ItemSealer: the MemorySealer keeps the
// key before any store writes its record, so it seals as SealContent does.
func (m *MemorySealer) SealPreparedContent(
	ctx context.Context, p secret.PreparedItemKey, binding []byte, r io.Reader,
) (io.Reader, error) {
	return m.SealContent(ctx, p.Ref(), binding, r)
}

// OpenContent implements secret.ItemSealer. It returns secret.ErrDecrypt for
// content of another item or binding, or changed content.
func (m *MemorySealer) OpenContent(
	_ context.Context, ref secret.ItemRef, binding []byte, r io.Reader,
) (io.ReadCloser, error) {
	aead, err := m.key(ref)
	if err != nil {
		return nil, err
	}

	sealed, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read content: %w", err)
	}

	if len(sealed) < aead.NonceSize() {
		return nil, secret.ErrDecrypt
	}

	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], memoryAAD(ref, binding))
	if err != nil {
		return nil, secret.ErrDecrypt
	}

	return io.NopCloser(bytes.NewReader(plain)), nil
}

// SealContents implements secret.ItemSealer: it seals each part as
// SealContent does.
func (m *MemorySealer) SealContents(
	ctx context.Context, ref secret.ItemRef, parts []secret.ContentPart,
) ([][]byte, error) {
	out := make([][]byte, 0, len(parts))

	for i := range parts {
		r, err := m.SealContent(ctx, ref, parts[i].Binding, bytes.NewReader(parts[i].Data))
		if err != nil {
			return nil, err
		}

		sealed, err := io.ReadAll(r)
		if err != nil {
			return nil, fmt.Errorf("read sealed part %d: %w", i, err)
		}

		out = append(out, sealed)
	}

	return out, nil
}

// OpenContents implements secret.ItemSealer: it opens each part as
// OpenContent does.
func (m *MemorySealer) OpenContents(
	ctx context.Context, ref secret.ItemRef, parts []secret.ContentPart,
) ([][]byte, error) {
	out := make([][]byte, 0, len(parts))

	for i := range parts {
		r, err := m.OpenContent(ctx, ref, parts[i].Binding, bytes.NewReader(parts[i].Data))
		if err != nil {
			return nil, err
		}

		plain, err := io.ReadAll(r)
		if err = errors.Join(err, r.Close()); err != nil {
			return nil, fmt.Errorf("read opened part %d: %w", i, err)
		}

		out = append(out, plain)
	}

	return out, nil
}

// recordOf returns the record of the item key of ref, and makes the key when
// ref has none. It returns ErrShredded for a shredded key.
func (m *MemorySealer) recordOf(ref secret.ItemRef) (secret.ItemKey, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if k, ok := m.keys[ref]; ok {
		if k.shredded {
			return k.record, secret.ErrShredded
		}

		return k.record, nil
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return secret.ItemKey{}, fmt.Errorf("item key: %w", err)
	}

	block, err := aes.NewCipher(raw)
	if err != nil {
		return secret.ItemKey{}, fmt.Errorf("item key: %w", err)
	}

	aead, err := cipher.NewGCM(block)
	if err != nil {
		return secret.ItemKey{}, fmt.Errorf("item key: %w", err)
	}

	rec := newItemKeyAt(ref, "memory", time.Now().UTC().Truncate(time.Millisecond))
	m.keys[ref] = &memoryKey{aead: aead, record: rec, shredded: false}

	return rec, nil
}

// key returns the item key of ref, with the errors of the port.
func (m *MemorySealer) key(ref secret.ItemRef) (cipher.AEAD, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	k, ok := m.keys[ref]

	switch {
	case !ok:
		return nil, secret.ErrKeyNotFound
	case k.shredded:
		return nil, secret.ErrShredded
	default:
		return k.aead, nil
	}
}
