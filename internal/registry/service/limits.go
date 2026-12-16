package service

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/registry"
)

// Limits bounds a staged upload and the unpack of a provider release.
type Limits struct {
	request, unpacked, files, file, expansion, manifest int64
}

// LimitValues names each bound at construction. Sizes are in bytes.
type LimitValues struct {
	Request, Unpacked, Files, File, Expansion, Manifest int64
}

// NewLimits checks the byte, file count and expansion bounds.
func NewLimits(v LimitValues) (Limits, error) {
	// Defense in depth: a caller cannot disable a check with a non-positive bound.
	if v.Request <= 0 || v.Unpacked <= 0 || v.Files <= 0 || v.File <= 0 || v.Expansion <= 0 || v.Manifest <= 0 {
		return Limits{}, fmt.Errorf("%w: each registry limit must be positive", registry.ErrInvalid)
	}
	return Limits{v.Request, v.Unpacked, v.Files, v.File, v.Expansion, v.Manifest}, nil
}

// RequestBytes bounds one staged file.
func (l Limits) RequestBytes() int64 { return l.request }

// UnpackedBytes bounds all files of one archive together.
func (l Limits) UnpackedBytes() int64 { return l.unpacked }

// Files bounds the file count of one archive.
func (l Limits) Files() int64 { return l.files }

// FileBytes bounds one unpacked file.
func (l Limits) FileBytes() int64 { return l.file }

// Expansion bounds the ratio of unpacked to compressed bytes.
func (l Limits) Expansion() int64 { return l.expansion }

// ManifestBytes bounds the separate manifest file.
func (l Limits) ManifestBytes() int64 { return l.manifest }
