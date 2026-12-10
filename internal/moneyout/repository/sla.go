package repository

import (
	"context"
	"fmt"
	"time"
)

// SLARoute is one route a class's attempts used.
type SLARoute struct {
	BankMiddleware string `json:"bank_middleware"`
	Rail           string `json:"rail"`
	Attempts       int64  `json:"attempts"`
	Succeeded      int64  `json:"succeeded"`
}

// SLAClass is one service class's indicators over a period of received
// transfers (orchestrator T§3.1, SLI-1 to SLI-4; SLI-5 comes with cost in
// O3). Rates and percentiles are nil when nothing measures them.
type SLAClass struct {
	Class string `json:"service_class"`
	Total int64  `json:"transfers"`
	// SLI-1: received → first dispatch.
	Dispatched    int64    `json:"dispatched"`
	DecisionP50Ms *float64 `json:"decision_p50_ms"`
	DecisionP99Ms *float64 `json:"decision_p99_ms"`
	// SLI-2: received → SUCCEEDED or FAILED.
	Terminal   int64    `json:"terminal"`
	FinalP50Ms *float64 `json:"final_p50_ms"`
	FinalP95Ms *float64 `json:"final_p95_ms"`
	FinalP99Ms *float64 `json:"final_p99_ms"`
	WithTarget int64    `json:"with_target"` // terminal, timed, with a target
	Met        int64    `json:"met"`         // of those, final within the target
	Attainment *float64 `json:"attainment"`  // met ÷ with_target
	// SLI-3: SUCCEEDED ÷ (terminal − beneficiary refusals).
	Succeeded           int64    `json:"succeeded"`
	BeneficiaryRefusals int64    `json:"beneficiary_refusals"`
	SuccessRatio        *float64 `json:"success_ratio"`
	// SLI-4: transfers that went to NEEDS_MANUAL_REVIEW ÷ all.
	Reviewed       int64    `json:"reviewed"`
	AmbiguityRatio *float64 `json:"ambiguity_ratio"`
	// T§3.3: the routes the class used, and the one bank middleware it
	// depended on when there was only one.
	Routes               []SLARoute `json:"routes"`
	SingleBankMiddleware string     `json:"single_bank_middleware,omitempty"`
}

// Beneficiary refusals: a correct answer, not a failure of the service
// (T§3.1 SLI-3).
var beneficiaryRefusals = []string{"INVALID_ACCOUNT", "ACCOUNT_CLOSED", "NAME_MISMATCH"}

// SLA computes the indicators of transfers received in [from, to), per
// class, or for class alone when it isn't "".
func (s *Store) SLA(ctx context.Context, class string, from, to time.Time) ([]SLAClass, error) {
	rows, err := s.db.Query(ctx, `WITH t AS (
			SELECT tr.service_class, tr.state, tr.review_reason, tr.sla_target_ms,
				extract(epoch FROM tr.completed_at - tr.created_at) * 1000 AS final_ms,
				extract(epoch FROM (SELECT a.created_at FROM attempts a WHERE a.transfer_id = tr.transfer_id AND a.attempt_no = 1)
					- tr.created_at) * 1000 AS decision_ms,
				(SELECT a.reason FROM attempts a WHERE a.transfer_id = tr.transfer_id AND a.attempt_no = tr.current_attempt) AS final_reason
			FROM transfers tr
			WHERE tr.created_at >= $1 AND tr.created_at < $2 AND ($3 = '' OR tr.service_class = $3))
		SELECT service_class, count(*),
			count(decision_ms), percentile_cont(0.5) WITHIN GROUP (ORDER BY decision_ms), percentile_cont(0.99) WITHIN GROUP (ORDER BY decision_ms),
			count(*) FILTER (WHERE state IN ('SUCCEEDED', 'FAILED')),
			percentile_cont(0.5) WITHIN GROUP (ORDER BY final_ms), percentile_cont(0.95) WITHIN GROUP (ORDER BY final_ms),
			percentile_cont(0.99) WITHIN GROUP (ORDER BY final_ms),
			count(*) FILTER (WHERE final_ms IS NOT NULL AND sla_target_ms IS NOT NULL),
			count(*) FILTER (WHERE final_ms IS NOT NULL AND sla_target_ms IS NOT NULL AND final_ms <= sla_target_ms),
			count(*) FILTER (WHERE state = 'SUCCEEDED'),
			count(*) FILTER (WHERE state = 'FAILED' AND final_reason = ANY($4)),
			count(*) FILTER (WHERE coalesce(review_reason, '') <> '')
		FROM t GROUP BY service_class ORDER BY service_class`, from, to, class, beneficiaryRefusals)
	if err != nil {
		return nil, fmt.Errorf("sla: %w", err)
	}
	var out []SLAClass
	byClass := map[string]int{}
	for rows.Next() {
		var c SLAClass
		if err := rows.Scan(&c.Class, &c.Total, &c.Dispatched, &c.DecisionP50Ms, &c.DecisionP99Ms, &c.Terminal,
			&c.FinalP50Ms, &c.FinalP95Ms, &c.FinalP99Ms, &c.WithTarget, &c.Met, &c.Succeeded, &c.BeneficiaryRefusals, &c.Reviewed); err != nil {
			rows.Close()
			return nil, fmt.Errorf("sla: %w", err)
		}
		c.Attainment = ratio(c.Met, c.WithTarget)
		c.SuccessRatio = ratio(c.Succeeded, c.Terminal-c.BeneficiaryRefusals)
		c.AmbiguityRatio = ratio(c.Reviewed, c.Total)
		c.Routes = []SLARoute{}
		byClass[c.Class] = len(out)
		out = append(out, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sla: %w", err)
	}
	rows, err = s.db.Query(ctx, `SELECT tr.service_class, a.bank_middleware, a.rail, count(*), count(*) FILTER (WHERE a.status = 'SUCCEEDED')
		FROM transfers tr JOIN attempts a ON a.transfer_id = tr.transfer_id
		WHERE tr.created_at >= $1 AND tr.created_at < $2 AND ($3 = '' OR tr.service_class = $3)
		GROUP BY 1, 2, 3 ORDER BY 1, 2, 3`, from, to, class)
	if err != nil {
		return nil, fmt.Errorf("sla routes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cls string
		var r SLARoute
		if err := rows.Scan(&cls, &r.BankMiddleware, &r.Rail, &r.Attempts, &r.Succeeded); err != nil {
			return nil, fmt.Errorf("sla routes: %w", err)
		}
		if i, ok := byClass[cls]; ok {
			out[i].Routes = append(out[i].Routes, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sla routes: %w", err)
	}
	for i := range out {
		bmws := map[string]bool{}
		for _, r := range out[i].Routes {
			bmws[r.BankMiddleware] = true
		}
		if len(bmws) == 1 {
			out[i].SingleBankMiddleware = out[i].Routes[0].BankMiddleware
		}
	}
	return out, nil
}

func ratio(n, d int64) *float64 {
	if d <= 0 {
		return nil
	}
	r := float64(n) / float64(d)
	return &r
}
