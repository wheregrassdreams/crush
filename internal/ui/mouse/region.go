package mouse

// Region returns a copy of the most recently pushed region with the given
// ID. It is primarily useful for tests that assert the painted geometry and
// opacity of a registered surface.
func (r *Router) Region(id string) (Region, bool) {
	for i := len(r.regions) - 1; i >= 0; i-- {
		if r.regions[i].ID == id {
			return r.regions[i], true
		}
	}
	return Region{}, false
}
