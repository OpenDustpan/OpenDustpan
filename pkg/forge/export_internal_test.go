package forge

// KeptForges returns the number of the Forges that s keeps for the next Opens.
func (s *Service) KeptForges() int {
	s.kept.mu.Lock()
	defer s.kept.mu.Unlock()

	return len(s.kept.byConnection)
}
