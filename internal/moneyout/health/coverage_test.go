package health

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// shipped is config/money-out/routing.yaml: instant on INTRABANK, BIFAST,
// RTOL; standard on SKNBI, BIFAST; high_value on RTGS, SKNBI (bank D
// only), the last two rails weekdays 06:30/08:00 to 15:00 WIB.
func shipped(t *testing.T) *routing.Config {
	t.Helper()
	b, err := os.ReadFile("../../../config/money-out/routing.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c, err := routing.ParseMode(b, routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	return c.Config()
}

var (
	wednesday10 = time.Date(2026, 12, 9, 10, 0, 0, 0, wib) // RTGS and SKNBI open
	saturday10  = time.Date(2026, 12, 12, 10, 0, 0, 0, wib)
	wednesday07 = time.Date(2026, 12, 9, 7, 0, 0, 0, wib) // RTGS open, SKNBI not yet (08:00)
)

func viewWith(down ...string) map[Route]RouteHealth {
	v := map[Route]RouteHealth{}
	for _, d := range down {
		b, r, _ := strings.Cut(d, "/")
		v[Route{b, r}] = RouteHealth{Route: Route{b, r}, State: Down}
	}
	return v
}

func coverageOf(cs []ClassCoverage, class string) ClassCoverage {
	for _, c := range cs {
		if c.Class == class {
			return c
		}
	}
	return ClassCoverage{}
}

func names(rs []Route) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.BankMiddleware+"/"+r.Rail)
	}
	return strings.Join(s, " ")
}

// O6.1 (T§11.3 money-out-single-route): a class's routes are its rails on
// each enabled bank middleware, inside their windows, INTRABANK left out;
// a route that isn't down counts as up (degraded too). A class in its
// hours with one route up of two or more open is single_route, with none
// no_route; outside its hours (nothing open) it's fine, and so is a class
// whose windows open one route while that route is up.
func TestClassCoverage(t *testing.T) {
	cfg := shipped(t)
	cases := []struct {
		name, class string
		at          time.Time
		view        map[Route]RouteHealth
		open, up    string
		status      string
	}{
		{"instant, all up", "instant", wednesday10, viewWith(),
			"bank-middleware-a/BIFAST bank-middleware-a/RTOL bank-middleware-c/BIFAST bank-middleware-d/BIFAST",
			"bank-middleware-a/BIFAST bank-middleware-a/RTOL bank-middleware-c/BIFAST bank-middleware-d/BIFAST", ""},
		{"instant, A and C down", "instant", wednesday10, viewWith("bank-middleware-a/BIFAST", "bank-middleware-a/RTOL", "bank-middleware-c/BIFAST"),
			"bank-middleware-a/BIFAST bank-middleware-a/RTOL bank-middleware-c/BIFAST bank-middleware-d/BIFAST",
			"bank-middleware-d/BIFAST", ReasonSingleRoute},
		{"high_value in hours: D's two routes", "high_value", wednesday10, viewWith(),
			"bank-middleware-d/SKNBI bank-middleware-d/RTGS", "bank-middleware-d/SKNBI bank-middleware-d/RTGS", ""},
		{"high_value, D/RTGS down", "high_value", wednesday10, viewWith("bank-middleware-d/RTGS"),
			"bank-middleware-d/SKNBI bank-middleware-d/RTGS", "bank-middleware-d/SKNBI", ReasonSingleRoute},
		{"high_value, D down", "high_value", wednesday10, viewWith("bank-middleware-d/RTGS", "bank-middleware-d/SKNBI"),
			"bank-middleware-d/SKNBI bank-middleware-d/RTGS", "", ReasonNoRoute},
		{"high_value before SKNBI opens: RTGS alone, by its windows", "high_value", wednesday07, viewWith(),
			"bank-middleware-d/RTGS", "bank-middleware-d/RTGS", ""},
		{"high_value before SKNBI opens, RTGS down", "high_value", wednesday07, viewWith("bank-middleware-d/RTGS"),
			"bank-middleware-d/RTGS", "", ReasonNoRoute},
		{"high_value on a Saturday: outside its hours", "high_value", saturday10, viewWith("bank-middleware-d/RTGS"), "", "", ""},
		{"standard on a Saturday: BI-FAST only", "standard", saturday10, viewWith("bank-middleware-a/BIFAST", "bank-middleware-c/BIFAST"),
			"bank-middleware-a/BIFAST bank-middleware-c/BIFAST bank-middleware-d/BIFAST", "bank-middleware-d/BIFAST", ReasonSingleRoute},
	}
	for _, tc := range cases {
		c := coverageOf(Coverage(cfg, tc.view, tc.at), tc.class)
		if names(c.Open) != tc.open || names(c.Up) != tc.up || c.Status() != tc.status {
			t.Errorf("%s: open %q up %q status %q, want %q %q %q", tc.name, names(c.Open), names(c.Up), c.Status(), tc.open, tc.up, tc.status)
		}
	}
	// A degraded route still carries transfers: it counts as up.
	degraded := viewWith("bank-middleware-c/BIFAST", "bank-middleware-d/BIFAST")
	degraded[Route{"bank-middleware-a", "BIFAST"}] = RouteHealth{Route: Route{"bank-middleware-a", "BIFAST"}, State: Degraded}
	degraded[Route{"bank-middleware-a", "RTOL"}] = RouteHealth{Route: Route{"bank-middleware-a", "RTOL"}, State: Degraded}
	if c := coverageOf(Coverage(cfg, degraded, wednesday10), "instant"); names(c.Up) != "bank-middleware-a/BIFAST bank-middleware-a/RTOL" || c.Status() != "" {
		t.Errorf("A degraded, C and D down: up %q status %q, want A's two routes and fine", names(c.Up), c.Status())
	}
	// A disabled bank middleware's routes can't carry anything: not open.
	off := false
	for i := range cfg.BankMiddlewares {
		if cfg.BankMiddlewares[i].Name == "bank-middleware-c" {
			cfg.BankMiddlewares[i].Enabled = &off
		}
	}
	if c := coverageOf(Coverage(cfg, viewWith("bank-middleware-a/BIFAST", "bank-middleware-a/RTOL"), wednesday10), "instant"); names(c.Open) != "bank-middleware-a/BIFAST bank-middleware-a/RTOL bank-middleware-d/BIFAST" || c.Status() != ReasonSingleRoute {
		t.Errorf("C disabled, A down: open %q status %q, want A's and D's routes, single_route", names(c.Open), c.Status())
	}
	if Coverage(nil, nil, wednesday10) != nil {
		t.Error("no config: want no coverage")
	}
}

type covLine struct {
	Level, Event, Outcome, Reason, Class, Previous, BankMiddleware, Rail string
	Up, Open                                                             int
}

func coverageLines(t *testing.T, logs *bytes.Buffer) []covLine {
	t.Helper()
	var out []covLine
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		if m["event"] != "transfer.class_routes" {
			continue
		}
		s := func(k string) string { v, _ := m[k].(string); return v }
		n := func(k string) int { v, _ := m[k].(float64); return int(v) }
		out = append(out, covLine{s("level"), s("event"), s("outcome"), s("reason"), s("service_class"), s("previous"),
			s("bank_middleware"), s("rail"), n("routes_up"), n("routes_open")})
	}
	logs.Reset()
	return out
}

// O6.1: transfer.class_routes is logged when a class's status changes in
// the instance's view, once: warn failure on entering single_route or
// no_route (with the one route up), info success on leaving it, nothing
// while it stays, and nothing for a class that starts fine.
func TestClassCoverageLoggedOnChange(t *testing.T) {
	cfg := shipped(t)
	logs := &bytes.Buffer{}
	ctx := logger.WithContext(context.Background(), logger.New(logs, slog.LevelDebug, "money-out-middleware"))
	s := &Snapshot{}

	s.noteCoverage(ctx, cfg, viewWith(), wednesday10)
	if got := coverageLines(t, logs); len(got) != 0 {
		t.Fatalf("all up: want no line, got %+v", got)
	}
	single := viewWith("bank-middleware-a/BIFAST", "bank-middleware-a/RTOL", "bank-middleware-c/BIFAST")
	s.noteCoverage(ctx, cfg, single, wednesday10)
	got := coverageLines(t, logs)
	want := covLine{"warn", "transfer.class_routes", "failure", ReasonSingleRoute, "instant", "", "bank-middleware-d", "BIFAST", 1, 4}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("A and C down: got %+v, want one %+v", got, want)
	}
	s.noteCoverage(ctx, cfg, single, wednesday10.Add(time.Minute))
	if got := coverageLines(t, logs); len(got) != 0 {
		t.Fatalf("still single: want no line, got %+v", got)
	}
	none := viewWith("bank-middleware-a/BIFAST", "bank-middleware-a/RTOL", "bank-middleware-c/BIFAST", "bank-middleware-d/BIFAST")
	s.noteCoverage(ctx, cfg, none, wednesday10)
	got = coverageLines(t, logs)
	if len(got) != 2 || got[0].Class != "instant" || got[0].Reason != ReasonNoRoute || got[1].Class != "standard" || got[1].Reason != ReasonSingleRoute {
		t.Fatalf("every BI-FAST down: want instant no_route and standard single_route (D/SKNBI), got %+v", got)
	}
	s.noteCoverage(ctx, cfg, viewWith(), wednesday10)
	got = coverageLines(t, logs)
	if len(got) != 2 || got[0] != (covLine{"info", "transfer.class_routes", "success", "", "instant", ReasonNoRoute, "", "", 4, 4}) ||
		got[1].Outcome != "success" || got[1].Previous != ReasonSingleRoute {
		t.Fatalf("all back: want two success lines, got %+v", got)
	}

	// A restarted instance (a new snapshot) states a single route again.
	s2 := &Snapshot{}
	s2.noteCoverage(ctx, cfg, single, wednesday10)
	if got := coverageLines(t, logs); len(got) != 1 || got[0].Reason != ReasonSingleRoute {
		t.Fatalf("new instance: want the single route logged, got %+v", got)
	}

	// A class taken out of routing.yaml while single is logged once as removed.
	s2.coverage["express"] = ReasonSingleRoute
	s2.noteCoverage(ctx, cfg, single, wednesday10)
	if got := coverageLines(t, logs); len(got) != 1 || got[0].Class != "express" || got[0].Outcome != "success" || got[0].Previous != ReasonSingleRoute {
		t.Fatalf("removed class: want one success line, got %+v", got)
	}
	if _, ok := s2.coverage["express"]; ok {
		t.Fatal("removed class still tracked")
	}
}
