package health

import (
	"context"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// Coverage reasons: a class in its hours left with one route not down of
// two or more open, or with none (orchestrator O6.1, T§11.3
// money-out-single-route).
const (
	ReasonSingleRoute = "single_route"
	ReasonNoRoute     = "no_route"
)

// ClassCoverage is one service class's routes at a moment: Open are the
// routes that can carry it now (routing.Config.ClassRoutes: its rails,
// inside their windows, INTRABANK left out), Up those of them not down.
type ClassCoverage struct {
	Class string  `json:"service_class"`
	Open  []Route `json:"open"`
	Up    []Route `json:"up"`
}

// Status is "" while the class has two routes up, is outside its hours
// (no route open), or has the one route its windows open and that route is
// up; else ReasonSingleRoute (one up of two or more open: the others went
// down) or ReasonNoRoute (none up). A single open route is the
// configuration's doing, not an incident: high_value has only RTGS from
// 06:30 until SKNBI opens at 08:00 every weekday (found by the O6 Mac
// regression, a ticket each weekday morning).
func (c ClassCoverage) Status() string {
	switch {
	case len(c.Open) == 0 || len(c.Up) >= 2:
		return ""
	case len(c.Up) == 0:
		return ReasonNoRoute
	case len(c.Open) == 1:
		return ""
	default:
		return ReasonSingleRoute
	}
}

// Coverage is each configured class's coverage at now, by the routes'
// states in view; a route view doesn't hold counts as up.
func Coverage(cfg *routing.Config, view map[Route]RouteHealth, now time.Time) []ClassCoverage {
	if cfg == nil {
		return nil
	}
	var out []ClassCoverage
	for _, class := range cfg.ClassNames() {
		c := ClassCoverage{Class: class, Open: []Route{}, Up: []Route{}}
		for _, cand := range cfg.ClassRoutes(class, now) {
			r := Route{BankMiddleware: cand.BankMiddleware, Rail: cand.Rail}
			c.Open = append(c.Open, r)
			if h, ok := view[r]; !ok || h.State != Down {
				c.Up = append(c.Up, r)
			}
		}
		out = append(out, c)
	}
	return out
}

// noteCoverage logs transfer.class_routes when a class's status changes
// in this instance's view (every instance logs its own, as each refreshes
// its own view; they agree): failure (warn) on entering single_route or
// no_route, success (info) on leaving it. A class first seen in either
// is logged too, so a restarted instance states it again.
func (s *Snapshot) noteCoverage(ctx context.Context, cfg *routing.Config, view map[Route]RouteHealth, now time.Time) {
	log := logger.FromContext(ctx)
	seen := map[string]bool{}
	for _, c := range Coverage(cfg, view, now) {
		seen[c.Class] = true
		status, known := s.coverage[c.Class]
		next := c.Status()
		if next == status && (known || next == "") {
			continue
		}
		if s.coverage == nil {
			s.coverage = map[string]string{}
		}
		s.coverage[c.Class] = next
		attrs := []any{"event", "transfer.class_routes", "service_class", c.Class, "routes_up", len(c.Up), "routes_open", len(c.Open)}
		if next == "" {
			log.InfoContext(ctx, "service class has two routes up again, or is outside its hours",
				append(attrs, "outcome", "success", "previous", status)...)
			continue
		}
		if len(c.Up) == 1 {
			attrs = append(attrs, "bank_middleware", c.Up[0].BankMiddleware, "rail", c.Up[0].Rail)
		}
		log.WarnContext(ctx, "service class has one route or none up in its hours", append(attrs, "outcome", "failure", "reason", next)...)
	}
	for class, status := range s.coverage { // a class no longer configured
		if seen[class] {
			continue
		}
		delete(s.coverage, class)
		if status != "" {
			log.InfoContext(ctx, "service class no longer configured", "event", "transfer.class_routes", "service_class", class,
				"outcome", "success", "previous", status, "removed", true)
		}
	}
}

// Classes is each configured class's coverage now, on the last refreshed
// view (orchestrator O6.1, shown on GET /routes/health).
func (s *Snapshot) Classes() []ClassCoverage {
	if s.cfg == nil {
		return nil
	}
	return Coverage(s.cfg(), *s.view.Load(), s.now())
}
