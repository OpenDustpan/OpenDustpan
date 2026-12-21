package gitfetch

// SetMaxPackForTest sets the byte limit of a after New, so that a test can
// give Fetch a limit that New refuses.
func (a *Adapter) SetMaxPackForTest(n int64) {
	a.maxPack = n
}
