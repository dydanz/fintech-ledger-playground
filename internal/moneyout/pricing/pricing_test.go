package pricing_test

import (
	"math"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"fintech-ledger-playground/internal/moneyout/pricing"
)

func parse(t *testing.T, y string) pricing.Schedule {
	t.Helper()
	var s pricing.Schedule
	if err := yaml.Unmarshal([]byte(y), &s); err != nil {
		t.Fatalf("yaml %q: %v", y, err)
	}
	return s
}

// TestFeeSchedules: each form of T§6.1, including a percentage rounded
// down to the minor unit and clamped to min and max.
func TestFeeSchedules(t *testing.T) {
	cases := []struct {
		name   string
		yaml   string
		amount int64
		want   int64
	}{
		{"flat", "flat: 2500", 1_000_000, 2500},
		{"flat ignores the amount", "flat: 2500", 999_999_999_999, 2500},
		{"flat zero", "flat: 0", 50_000, 0},
		{"percent", "percent_bp: 1", 300_000_000, 30_000},
		{"percent rounds down", "percent_bp: 3", 333_333, 99}, // 99.9999
		{"percent below min", "{percent_bp: 1, min: 25000, max: 100000}", 10_000_000, 25_000},
		{"percent inside", "{percent_bp: 1, min: 25000, max: 100000}", 500_000_000, 50_000},
		{"percent above max", "{percent_bp: 1, min: 25000, max: 100000}", 5_000_000_000, 100_000},
		{"percent at max", "{percent_bp: 1, min: 25000, max: 100000}", 1_000_000_000, 100_000},
		{"percent no max", "{percent_bp: 10000, min: 1}", 7, 7},
		{"percent huge amount, no overflow", "percent_bp: 9999", math.MaxInt64, math.MaxInt64/10000*9999 + math.MaxInt64%10000*9999/10000},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := parse(t, c.yaml)
			if err := s.Validate(); err != nil {
				t.Fatalf("valid schedule refused: %v", err)
			}
			if got := s.Expected(c.amount, 0); got != c.want {
				t.Fatalf("Expected(%d) = %d, want %d", c.amount, got, c.want)
			}
		})
	}
}

// TestTierUsesMonthCount: the highest tier the month's count has reached.
func TestTierUsesMonthCount(t *testing.T) {
	s := parse(t, `{flat: 2500, tiers: [{from_month_count: 100, flat: 1500}, {from_month_count: 1000, percent_bp: 1, min: 500, max: 900}]}`)
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ count, amount, want int64 }{
		{0, 1_000_000, 2500}, {99, 1_000_000, 2500}, {100, 1_000_000, 1500}, {999, 1_000_000, 1500},
		{1000, 1_000_000, 500}, {1000, 7_000_000, 700}, {5000, 90_000_000, 900},
	} {
		if got := s.Expected(c.amount, c.count); got != c.want {
			t.Errorf("Expected(%d, month count %d) = %d, want %d", c.amount, c.count, got, c.want)
		}
	}
}

func TestScheduleValidation(t *testing.T) {
	for _, c := range []struct{ yaml, want string }{
		{"{}", "needs flat or percent_bp"},
		{"{flat: 1, percent_bp: 1}", "can't both be set"},
		{"flat: -1", "flat must not be negative"},
		{"percent_bp: 10001", "percent_bp must be in [0, 10000]"},
		{"{flat: 1, min: 2}", "min and max apply only to percent_bp"},
		{"{percent_bp: 1, min: 5, max: 4}", "min must not be above max"},
		{"{flat: 1, tiers: [{from_month_count: 10, flat: 1}, {from_month_count: 10, flat: 1}]}", "tiers ascend"},
		{"{flat: 1, tiers: [{from_month_count: 0, flat: 1}]}", "tiers ascend"},
		{"{flat: 1, tiers: [{from_month_count: 5}]}", "tiers[0]: needs flat or percent_bp"},
	} {
		err := parse(t, c.yaml).Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.yaml, err, c.want)
		}
	}
}
