// Package health measures each route (bank middleware, rail) from MOM's own
// attempts (orchestrator T§5): the route_stats job folds attempt changes
// into per-minute rows, and every instance keeps an in-memory snapshot of
// the recent ones with rates, percentiles and a state. Routing never queries
// for health; in O1 nothing routes on it yet.
package health

import (
	"time"

	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/repository"
)

// Bounds are the histograms' bucket upper bounds, inclusive; one more bucket
// holds everything above the last (T§10.1).
var Bounds = [...]time.Duration{100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond, time.Second,
	2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, time.Minute, 5 * time.Minute}

// Buckets is the number of histogram buckets, +inf included.
const Buckets = len(Bounds) + 1

// Hist counts samples per bucket.
type Hist [Buckets]int64

// Bucket is the index of the bucket holding d.
func Bucket(d time.Duration) int {
	for i, b := range Bounds {
		if d <= b {
			return i
		}
	}
	return len(Bounds)
}

func (h *Hist) Add(d time.Duration) { h[Bucket(d)]++ }

func (h Hist) Total() int64 {
	var n int64
	for _, c := range h {
		n += c
	}
	return n
}

func (h Hist) Plus(o Hist) Hist {
	for i := range h {
		h[i] += o[i]
	}
	return h
}

// Percentile is the p quantile (0 < p <= 1), interpolated linearly inside
// its bucket; 0 for an empty histogram. In the +inf bucket only the lower
// edge is known, so that is returned: the true value is at least that.
func (h Hist) Percentile(p float64) time.Duration {
	total := h.Total()
	if total == 0 {
		return 0
	}
	rank := p * float64(total)
	var seen int64
	for i, c := range h {
		if c == 0 || float64(seen+c) < rank {
			seen += c
			continue
		}
		if i == len(Bounds) {
			return Bounds[len(Bounds)-1]
		}
		var lo time.Duration
		if i > 0 {
			lo = Bounds[i-1]
		}
		frac := (rank - float64(seen)) / float64(c)
		return lo + time.Duration(frac*float64(Bounds[i]-lo))
	}
	return Bounds[len(Bounds)-1]
}

func fromSlice(s []int64) Hist {
	var h Hist
	copy(h[:], s)
	return h
}

// Route is a (bank middleware, rail).
type Route struct {
	BankMiddleware string `json:"bank_middleware"`
	Rail           string `json:"rail"`
}

// Key is a route's minute.
type Key struct {
	Route
	Minute time.Time
}

// Counts is a route_stats row's numbers.
type Counts struct {
	Calls, Succeeded, FailedDefinitive, FailedCounted, Unknown int64
	FirstAnswer, Final                                         Hist
}

func (c *Counts) Add(o Counts) {
	c.Calls += o.Calls
	c.Succeeded += o.Succeeded
	c.FailedDefinitive += o.FailedDefinitive
	c.FailedCounted += o.FailedCounted
	c.Unknown += o.Unknown
	c.FirstAnswer = c.FirstAnswer.Plus(o.FirstAnswer)
	c.Final = c.Final.Plus(o.Final)
}

// Fold counts what's new about each attempt, in the minute it happened:
// the dispatch (calls), the first answer (its latency from the dispatch),
// becoming UNKNOWN, and the final outcome (its time from the dispatch, for
// an attempt that reached the bank). It returns the deltas and the
// attempts' new stats_folded; an attempt with nothing new gets no mark.
func Fold(as []repository.StatsAttempt) (map[Key]*Counts, []repository.FoldMark) {
	deltas := map[Key]*Counts{}
	at := func(a repository.StatsAttempt, t time.Time) *Counts {
		k := Key{Route: Route{a.BankMiddleware, a.Rail}, Minute: t.UTC().Truncate(time.Minute)}
		if deltas[k] == nil {
			deltas[k] = &Counts{}
		}
		return deltas[k]
	}
	var marks []repository.FoldMark
	for _, a := range as {
		f := a.Folded
		if f&repository.FoldedFinal != 0 {
			continue
		}
		if f&repository.FoldedCall == 0 {
			at(a, a.CreatedAt).Calls++
			f |= repository.FoldedCall
		}
		if a.FirstAnswerAt != nil && f&repository.FoldedFirstAnswer == 0 {
			at(a, *a.FirstAnswerAt).FirstAnswer.Add(a.FirstAnswerAt.Sub(a.CreatedAt))
			f |= repository.FoldedFirstAnswer
		}
		if a.UnknownAt != nil && f&repository.FoldedUnknown == 0 {
			at(a, *a.UnknownAt).Unknown++
			f |= repository.FoldedUnknown
		}
		if a.Status == "SUCCEEDED" || a.Status == "FAILED" {
			end := a.CreatedAt
			if a.FinalAt != nil {
				end = *a.FinalAt
			}
			c := at(a, end)
			if a.Status == "SUCCEEDED" {
				c.Succeeded++
			} else {
				c.FailedDefinitive++
				if contract.Reason(a.Reason).CountsAgainstRoute() {
					c.FailedCounted++
				}
			}
			if a.ReachedBank && a.FinalAt != nil {
				c.Final.Add(end.Sub(a.CreatedAt))
			}
			// Nothing changes after the final outcome: mark every bit, so
			// a first answer or UNKNOWN that never happened isn't waited for.
			f = repository.FoldedAll
		}
		if f != a.Folded {
			marks = append(marks, repository.FoldMark{TransferID: a.TransferID, AttemptNo: a.AttemptNo, Folded: f})
		}
	}
	return deltas, marks
}

// Stats are a route's numbers over a period, with what's derived from them.
type Stats struct {
	Calls            int64         `json:"calls"`
	Succeeded        int64         `json:"succeeded"`
	FailedDefinitive int64         `json:"failed_definitive"`
	FailedCounted    int64         `json:"failed_counted"`
	Unknown          int64         `json:"unknown"`
	SuccessRate      *float64      `json:"success_rate"` // succeeded ÷ (succeeded + failed_counted); nil without outcomes
	UnknownRate      *float64      `json:"unknown_rate"` // unknown ÷ calls; nil without calls
	FirstAnswerP50   time.Duration `json:"-"`
	FirstAnswerP95   time.Duration `json:"-"`
	FinalP50         time.Duration `json:"-"`
	FinalP95         time.Duration `json:"-"`
	FirstAnswers     int64         `json:"first_answers"` // samples behind the first-answer percentiles
	Finals           int64         `json:"finals"`        // and behind the final ones
}

// Derive fills in the rates (not the percentiles, which need histograms).
func (s *Stats) Derive() {
	s.SuccessRate, s.UnknownRate = nil, nil
	if d := s.Succeeded + s.FailedCounted; d > 0 {
		r := float64(s.Succeeded) / float64(d)
		s.SuccessRate = &r
	}
	if s.Calls > 0 {
		r := float64(s.Unknown) / float64(s.Calls)
		s.UnknownRate = &r
	}
}

// StatsOf derives Stats from counts.
func StatsOf(c Counts) Stats {
	s := Stats{Calls: c.Calls, Succeeded: c.Succeeded, FailedDefinitive: c.FailedDefinitive, FailedCounted: c.FailedCounted,
		Unknown: c.Unknown, FirstAnswerP50: c.FirstAnswer.Percentile(0.5), FirstAnswerP95: c.FirstAnswer.Percentile(0.95),
		FinalP50: c.Final.Percentile(0.5), FinalP95: c.Final.Percentile(0.95), FirstAnswers: c.FirstAnswer.Total(), Finals: c.Final.Total()}
	s.Derive()
	return s
}
