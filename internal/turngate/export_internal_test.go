package turngate

// Sources returns the count of the sources that the gate remembers.
func (g *Gate) Sources() int {
	g.mu.Lock()
	defer g.mu.Unlock()

	return len(g.sources)
}

// Sources returns the count of the sources that the cap remembers.
func (c *Cap) Sources() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.held)
}
