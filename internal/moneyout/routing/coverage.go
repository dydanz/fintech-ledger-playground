package routing

import (
	"slices"
	"time"
)

// ClassNames are the configured service classes, sorted (the built-in
// default when routing.yaml has none).
func (c *Config) ClassNames() []string {
	names := make([]string, 0, len(c.classes()))
	for n := range c.classes() {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// ClassRoutes are the routes that can carry class's transfers at t
// (orchestrator O6.1, T§11.3 money-out-single-route): each enabled bank
// middleware's rails that the class allows (every rail when it lists
// none), inside the rail's window. INTRABANK is left out: it carries only
// its home bank's own customers, so it never stands in for another route.
// Maintenance isn't checked here: it makes the route down in its health.
func (c *Config) ClassRoutes(class string, t time.Time) []Candidate {
	sc, ok := c.Class(class)
	if !ok {
		return nil
	}
	var out []Candidate
	for _, b := range c.BankMiddlewares {
		if !b.enabled() {
			continue
		}
		for _, rail := range b.Rails {
			if rail == RailIntrabank || (len(sc.Rails) > 0 && !slices.Contains(sc.Rails, rail)) || !c.RailOpen(rail, t) {
				continue
			}
			out = append(out, Candidate{BankMiddleware: b.Name, Rail: rail})
		}
	}
	return out
}
