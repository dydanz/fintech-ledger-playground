// Package pricing is a route's fee schedule (orchestrator TRD §6.1): what
// MOM expects a bank to charge for one transfer, used to choose routes and
// recorded on each attempt. Nothing here charges a user or books a fee
// (Q5). Every value is an integer in the configured currency's minor
// units; percentages are basis points, never float64 (repo rule).
package pricing

import (
	"errors"
	"fmt"
)

// Fee is one way to price a transfer: a flat fee, or a percentage of the
// amount in basis points clamped to [Min, Max] (0 is no bound).
type Fee struct {
	Flat      *int64 `yaml:"flat" json:"flat,omitempty"`
	PercentBP *int64 `yaml:"percent_bp" json:"percent_bp,omitempty"`
	Min       int64  `yaml:"min" json:"min,omitempty"`
	Max       int64  `yaml:"max" json:"max,omitempty"`
}

// Tier replaces the route's fee once this month's count of transfers on
// the route reaches FromMonthCount (T§6.1: volume tiers).
type Tier struct {
	FromMonthCount int64 `yaml:"from_month_count" json:"from_month_count"`
	Fee            `yaml:",inline"`
}

// Schedule is a route's fee, and its volume tiers in ascending order.
type Schedule struct {
	Fee   `yaml:",inline"`
	Tiers []Tier `yaml:"tiers" json:"tiers,omitempty"`
}

// Validate refuses a schedule that can't price every transfer: exactly
// one of flat or percent_bp per fee, nothing negative, min and max only
// with percent_bp and min ≤ max, tiers strictly ascending above 0.
func (s Schedule) Validate() error {
	errs := []error{s.Fee.validate("")}
	var prev int64
	for i, t := range s.Tiers {
		where := fmt.Sprintf("tiers[%d]: ", i)
		if t.FromMonthCount <= prev {
			errs = append(errs, fmt.Errorf("%sfrom_month_count must be above %d (tiers ascend)", where, prev))
		}
		prev = t.FromMonthCount
		errs = append(errs, t.Fee.validate(where))
	}
	return errors.Join(errs...)
}

func (f Fee) validate(where string) error {
	var errs []error
	switch {
	case f.Flat == nil && f.PercentBP == nil:
		errs = append(errs, fmt.Errorf("%sneeds flat or percent_bp", where))
	case f.Flat != nil && f.PercentBP != nil:
		errs = append(errs, fmt.Errorf("%sflat and percent_bp can't both be set", where))
	}
	if f.Flat != nil && *f.Flat < 0 {
		errs = append(errs, fmt.Errorf("%sflat must not be negative", where))
	}
	if f.PercentBP != nil && (*f.PercentBP < 0 || *f.PercentBP > 10000) {
		errs = append(errs, fmt.Errorf("%spercent_bp must be in [0, 10000]", where))
	}
	if f.Flat != nil && (f.Min != 0 || f.Max != 0) {
		errs = append(errs, fmt.Errorf("%smin and max apply only to percent_bp", where))
	}
	if f.Min < 0 || f.Max < 0 {
		errs = append(errs, fmt.Errorf("%smin and max must not be negative", where))
	}
	if f.Max != 0 && f.Min > f.Max {
		errs = append(errs, fmt.Errorf("%smin must not be above max", where))
	}
	return errors.Join(errs...)
}

// Expected is the fee for amount (minor units, ≥ 0) when monthCount
// transfers have already used the route this month: the highest tier whose
// FromMonthCount ≤ monthCount, else the base fee. A percentage is rounded
// down to the minor unit, then clamped. The schedule must be valid.
func (s Schedule) Expected(amount, monthCount int64) int64 {
	f := s.Fee
	for _, t := range s.Tiers {
		if monthCount >= t.FromMonthCount {
			f = t.Fee
		}
	}
	return f.of(amount)
}

func (f Fee) of(amount int64) int64 {
	if f.Flat != nil {
		return *f.Flat
	}
	if amount < 0 {
		amount = 0
	}
	bp := *f.PercentBP
	// amount × bp / 10000 without overflowing int64: split the amount.
	fee := amount/10000*bp + amount%10000*bp/10000
	if fee < f.Min {
		fee = f.Min
	}
	if f.Max != 0 && fee > f.Max {
		fee = f.Max
	}
	return fee
}
