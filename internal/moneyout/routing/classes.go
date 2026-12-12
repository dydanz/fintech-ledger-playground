package routing

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
)

// ServiceClass is one entry of routing.yaml's service_classes (orchestrator
// T§3.1, O1.1). In O1 a class only sets a transfer's deadline and SLA
// target; routing doesn't read it yet.
type ServiceClass struct {
	// Match is the amount band, inclusive, that derives this class when the
	// caller didn't ask for one. nil: the class is used only when asked for.
	Match *Limit `yaml:"match"`
	// Deadline is how long after it was received a transfer of this class
	// should be final (sla_deadline). 0 only for the built-in default: the
	// caller's MOM_INQUIRY_FOR applies.
	Deadline time.Duration `yaml:"deadline"`
	// TargetP95 is the class's SLI-2 target: time to final status.
	TargetP95 time.Duration `yaml:"target_p95"`
	// Version 2 only (T§10.3, O2.2). Rails limits the class to those rails
	// (empty: every rail); Weights are the scorers' weights, summing to 1;
	// MaxRisk is read by health_gate (O5.1), Inquiry by the inquiry
	// schedule (O5.4), Deferrable by deferral (O4.3).
	Rails      []string           `yaml:"rails"`
	Weights    map[string]float64 `yaml:"weights"`
	MaxRisk    float64            `yaml:"max_risk"`
	Inquiry    []time.Duration    `yaml:"inquiry"`
	Deferrable bool               `yaml:"deferrable"`
}

// defaultClasses applies when routing.yaml has no service_classes: every
// amount is instant, with MOM_INQUIRY_FOR as the deadline (O1.1).
var defaultClasses = map[string]ServiceClass{contract.ServiceClassInstant: {Match: &Limit{}}}

func (c *Config) classes() map[string]ServiceClass {
	if len(c.ServiceClasses) == 0 {
		return defaultClasses
	}
	return c.ServiceClasses
}

// Class is the named class; false when the config doesn't define it.
func (c *Config) Class(name string) (ServiceClass, bool) {
	sc, ok := c.classes()[name]
	return sc, ok
}

// ResolveClass is a transfer's class: the one asked for when the config
// defines it (asked true), else the one whose band holds amount. A class
// the contract allows but the config doesn't define falls back to the
// derived one, so a valid command is never stranded by MOM's config.
func (c *Config) ResolveClass(asked string, amount int64) (name string, sc ServiceClass, wasAsked bool) {
	cls := c.classes()
	if s, ok := cls[asked]; ok && asked != "" {
		return asked, s, true
	}
	for _, n := range slices.Sorted(maps.Keys(cls)) {
		s := cls[n]
		if s.Match != nil && amount >= s.Match.Min && (s.Match.Max == 0 || amount <= s.Match.Max) {
			return n, s, false
		}
	}
	// validate guarantees a band for every positive amount; this is only
	// reached for amount <= 0, which intake never passes.
	return contract.ServiceClassInstant, ServiceClass{}, false
}

// ClassOf is the class a request is routed for: the one recorded at intake
// when the config defines it, else the one its amount derives.
func (c *Config) ClassOf(req Request) (string, ServiceClass) {
	name, sc, _ := c.ResolveClass(req.ServiceClass, req.Amount)
	return name, sc
}

// validateClasses checks service_classes: known names, positive durations,
// a target within the deadline, and bands that cover every positive amount
// exactly once.
func (c *Config) validateClasses(bad func(string, ...any)) {
	if len(c.ServiceClasses) == 0 {
		return
	}
	type band struct {
		name     string
		min, max int64
	}
	var bands []band
	for name, sc := range c.ServiceClasses {
		if c.Version < 2 && (len(sc.Rails) > 0 || len(sc.Weights) > 0 || sc.MaxRisk != 0 || len(sc.Inquiry) > 0 || sc.Deferrable) {
			bad("service_classes %s: rails, weights, max_risk, inquiry and deferrable need version 2", name)
		}
		if !slices.Contains(contract.ServiceClasses, name) {
			bad("service_classes: unknown class %q", name)
			continue
		}
		if sc.Deadline <= 0 || sc.TargetP95 <= 0 {
			bad("service_classes %s: deadline and target_p95 must be positive", name)
		} else if sc.TargetP95 > sc.Deadline {
			bad("service_classes %s: target_p95 is after the deadline", name)
		}
		if sc.Match == nil {
			continue
		}
		if sc.Match.Min < 0 || sc.Match.Max < 0 || (sc.Match.Max > 0 && sc.Match.Min > sc.Match.Max) {
			bad("service_classes %s: match must be 0 <= min <= max", name)
			continue
		}
		bands = append(bands, band{name, sc.Match.Min, sc.Match.Max})
	}
	if len(bands) == 0 {
		bad("service_classes: no class has a match band, so a transfer that asks for none has no class")
		return
	}
	slices.SortFunc(bands, func(a, b band) int { return cmp.Compare(a.min, b.min) })
	if bands[0].min > 1 {
		bad("service_classes: amounts below %d have no class", bands[0].min)
	}
	for i := 1; i < len(bands); i++ {
		prev, cur := bands[i-1], bands[i]
		switch {
		case prev.max == 0 || cur.min <= prev.max:
			bad("service_classes: %s and %s overlap", prev.name, cur.name)
		case cur.min > prev.max+1:
			bad("service_classes: amounts %d-%d have no class", prev.max+1, cur.min-1)
		}
	}
	if last := bands[len(bands)-1]; last.max != 0 {
		bad("service_classes: amounts above %d have no class", last.max)
	}
}

// NextInquiry is when an open attempt of a transfer of class is next
// inquired, after an answer at now (orchestrator O5.4, T§9.3). With the
// class's inquiry schedule, the delays add up from from (the attempt's first
// answer), the last one repeated, and the first point after now is next:
// an inquiry that ran late doesn't push the later ones back. Without one
// (version 1, or a class that has none), now + def (MOM_INQUIRY_INTERVAL),
// as before. MOM_INQUIRY_FOR still ends inquiries.
func (c *Config) NextInquiry(class string, from, now time.Time, def time.Duration) time.Time {
	sc, ok := c.Class(class)
	if !ok || len(sc.Inquiry) == 0 {
		return now.Add(def)
	}
	at := from
	for _, d := range sc.Inquiry {
		if at = at.Add(d); at.After(now) {
			return at
		}
	}
	last := sc.Inquiry[len(sc.Inquiry)-1]
	return at.Add((now.Sub(at)/last + 1) * last)
}
