package mfasvc

import (
	"context"
)

// LearnGlassPasskeys loads the known break-glass passkeys now.
func (s *Service) LearnGlassPasskeys(ctx context.Context) error {
	return s.loadGlassHints(ctx)
}

// KnowsGlassPasskey reports whether the process knows the break-glass passkey
// with the credential ID id.
func (s *Service) KnowsGlassPasskey(id []byte) bool {
	return s.glass.queueOf(id) != nil
}
