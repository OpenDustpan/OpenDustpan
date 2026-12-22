package dustpan

import "context"

// FlushDenials writes the audit entries that wait in memory, as the end of Run
// does, so that a black-box test can read them without a wait.
func (s *Server) FlushDenials(ctx context.Context) { s.flushDenials(ctx) }
