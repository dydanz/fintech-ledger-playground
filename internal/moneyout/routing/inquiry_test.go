package routing_test

import (
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// O5.4, T§9.3: a class's inquiry delays add up from the attempt's first
// answer, the last one repeated; the next inquiry is the first point after
// now, so a late inquiry doesn't push the later ones back. A class without
// a schedule, or an unknown class, keeps MOM_INQUIRY_INTERVAL from now.
func TestNextInquiry(t *testing.T) {
	file := strings.Replace(v2, "inquiry: [2s, 5s]", "inquiry: [2s, 3s, 5s]", 1)
	c, err := routing.ParseMode([]byte(file), routing.Deps{}, routing.ModeV2)
	if err != nil {
		t.Fatal(err)
	}
	cfg := c.Config()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		after, want time.Duration // now and the answer: from t0
	}{
		{0, 2 * time.Second},               // the first answer
		{2 * time.Second, 5 * time.Second}, // the inquiry at 2s: 2+3
		{2100 * time.Millisecond, 5 * time.Second},
		{5 * time.Second, 10 * time.Second},  // 2+3+5
		{10 * time.Second, 15 * time.Second}, // then every 5s
		{12 * time.Second, 15 * time.Second}, // a late one keeps the grid
		{15 * time.Second, 20 * time.Second},
		{31 * time.Minute, 31*time.Minute + 5*time.Second},
		{4500 * time.Millisecond, 5 * time.Second}, // early (an event): the next point
	} {
		if got := cfg.NextInquiry("instant", t0, t0.Add(tc.after), time.Hour).Sub(t0); got != tc.want {
			t.Errorf("answer at +%s: next at +%s, want +%s", tc.after, got, tc.want)
		}
	}
	now := t0.Add(7 * time.Second)
	for _, class := range []string{"high_value", "standard", ""} { // no schedule, or not defined here
		if got := cfg.NextInquiry(class, t0, now, 5*time.Second); !got.Equal(now.Add(5 * time.Second)) {
			t.Errorf("class %q: next at %s, want now + MOM_INQUIRY_INTERVAL", class, got.Sub(t0))
		}
	}
	v1, err := routing.ParseWith([]byte(sample), routing.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	if got := v1.Config().NextInquiry("instant", t0, now, 5*time.Second); !got.Equal(now.Add(5 * time.Second)) {
		t.Errorf("version 1: next at %s, want now + MOM_INQUIRY_INTERVAL", got.Sub(t0))
	}
}
