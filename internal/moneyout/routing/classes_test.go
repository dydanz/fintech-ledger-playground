package routing_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

const classes = `
service_classes:
  instant:    {match: {max: 250000000}, deadline: 15m, target_p95: 60s}
  high_value: {match: {min: 250000001}, deadline: 30m, target_p95: 30m}
  standard:   {deadline: 4h, target_p95: 2h}
`

// TestServiceClassesConfig: service_classes' amount bands must cover every
// amount exactly once (O1.1). A class without match is only used when a
// caller asks for it.
func TestServiceClassesConfig(t *testing.T) {
	c := chain(t, sample+classes).Config()
	for _, tc := range []struct {
		asked  string
		amount int64
		want   string
		isAsk  bool
		dl     time.Duration
	}{
		{"", 1, "instant", false, 15 * time.Minute},
		{"", 250_000_000, "instant", false, 15 * time.Minute},
		{"", 250_000_001, "high_value", false, 30 * time.Minute},
		{"", 5_000_000_000, "high_value", false, 30 * time.Minute},
		{"standard", 1_000, "standard", true, 4 * time.Hour},
		{"high_value", 1_000, "high_value", true, 30 * time.Minute},
	} {
		name, sc, asked := c.ResolveClass(tc.asked, tc.amount)
		if name != tc.want || asked != tc.isAsk || sc.Deadline != tc.dl {
			t.Errorf("ResolveClass(%q, %d) = %s %v %v; want %s %v %v", tc.asked, tc.amount, name, asked, sc.Deadline, tc.want, tc.isAsk, tc.dl)
		}
	}
	if sc, ok := c.Class("instant"); !ok || sc.TargetP95 != time.Minute {
		t.Errorf("Class(instant) = %+v %v", sc, ok)
	}

	for name, mod := range map[string]string{
		"overlap":        strings.Replace(classes, "min: 250000001", "min: 250000000", 1),
		"gap":            strings.Replace(classes, "min: 250000001", "min: 250000002", 1),
		"no lowest band": strings.Replace(classes, "{max: 250000000}", "{min: 2, max: 250000000}", 1),
		"bounded top":    strings.Replace(classes, "{min: 250000001}", "{min: 250000001, max: 900000000}", 1),
		"unknown class":  strings.Replace(classes, "standard:", "express:", 1),
		"no band at all": "\nservice_classes:\n  standard: {deadline: 4h, target_p95: 2h}\n",
		"zero deadline":  strings.Replace(classes, "deadline: 15m", "deadline: 0s", 1),
		"no target":      strings.Replace(classes, ", target_p95: 60s", "", 1),
		"target past dl": strings.Replace(classes, "target_p95: 60s", "target_p95: 20m", 1),
		"negative band":  strings.Replace(classes, "{max: 250000000}", "{max: -1}", 1),
		"unknown field":  strings.Replace(classes, "deadline: 15m", "deadline: 15m, rails: [BIFAST]", 1),
		"bad duration":   strings.Replace(classes, "deadline: 15m", "deadline: soon", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := routing.Parse([]byte(sample + mod)); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

// Without service_classes, every amount is instant and the deadline is left
// to MOM_INQUIRY_FOR (0 here): a version 1 file from before O1 still loads.
func TestServiceClassesDefault(t *testing.T) {
	c := chain(t, sample).Config()
	for _, amount := range []int64{1, 250_000_001, 5_000_000_000} {
		name, sc, asked := c.ResolveClass("", amount)
		if name != "instant" || asked || sc.Deadline != 0 {
			t.Errorf("ResolveClass(%d) = %s %+v %v", amount, name, sc, asked)
		}
	}
	// A class the config doesn't define, asked for, falls back to the
	// derived one rather than strand the transfer.
	if name, _, asked := c.ResolveClass("high_value", 1_000); name != "instant" || asked {
		t.Errorf("unconfigured ask = %s %v", name, asked)
	}
}
