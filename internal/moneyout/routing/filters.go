package routing

import (
	"context"
	"slices"
)

// The filters orchestrator O2.2 adds (T§8.2).
func init() {
	Register(RuleMaintenance, func(c *Config) (Filter, error) { return maintenanceFilter{c}, nil })
	RegisterDep(RuleDrained, func(_ *Config, d Deps) (Filter, error) { return drainFilter{d.Health}, nil })
}

const (
	RuleMaintenance = "maintenance_window"
	RuleDrained     = "route_drained"
)

// maintenanceFilter drops a bank middleware during its declared
// maintenance windows (T§5.2), before any transfer fails on it.
type maintenanceFilter struct{ cfg *Config }

func (maintenanceFilter) Name() string { return RuleMaintenance }

func (f maintenanceFilter) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(f.Name(), in, func(c Candidate) (bool, string) {
		return !f.cfg.InMaintenance(c.BankMiddleware, req.Now), "maintenance"
	})
}

// drainFilter drops a route an operator drained (`route drain`, T§11.1),
// as the instance's health snapshot last saw it. Inquiries and attempts
// already open on the route aren't routing's: they continue.
type drainFilter struct{ view HealthView }

func (drainFilter) Name() string { return RuleDrained }

func (f drainFilter) Apply(_ context.Context, _ Request, in []Candidate) ([]Candidate, []Decision) {
	return filter(f.Name(), in, func(c Candidate) (bool, string) {
		return f.view == nil || !f.view.RouteHealth(c.BankMiddleware, c.Rail, 0).Drained, "drained"
	})
}

// classRails keeps, in a version 2 chain, the rails of the transfer's class
// (service_classes.<class>.rails; empty keeps every rail).
type classRails struct{ cfg *Config }

func (classRails) Name() string { return RuleServiceClass }

func (f classRails) Apply(_ context.Context, req Request, in []Candidate) ([]Candidate, []Decision) {
	_, sc := f.cfg.ClassOf(req)
	if len(sc.Rails) == 0 {
		return in, nil
	}
	return filter(f.Name(), in, func(c Candidate) (bool, string) {
		return slices.Contains(sc.Rails, c.Rail), "rail_not_in_class"
	})
}
