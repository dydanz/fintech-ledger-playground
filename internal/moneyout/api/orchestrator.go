package api

import (
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	coreapi "fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/pricing"
	"fintech-ledger-playground/internal/moneyout/repository"
	"fintech-ledger-playground/internal/moneyout/routing"
)

type statsView struct {
	Calls            int64    `json:"calls"`
	Succeeded        int64    `json:"succeeded"`
	FailedDefinitive int64    `json:"failed_definitive"`
	FailedCounted    int64    `json:"failed_counted"`
	Unknown          int64    `json:"unknown"`
	SuccessRate      *float64 `json:"success_rate"`
	UnknownRate      *float64 `json:"unknown_rate"`
	FirstAnswerP50Ms *float64 `json:"first_answer_p50_ms"`
	FirstAnswerP95Ms *float64 `json:"first_answer_p95_ms"`
	FinalP50Ms       *float64 `json:"final_p50_ms"`
	FinalP95Ms       *float64 `json:"final_p95_ms"`
	FirstAnswers     int64    `json:"first_answers"`
	Finals           int64    `json:"finals"`
}

func ms(d time.Duration, samples int64) *float64 {
	if samples == 0 {
		return nil
	}
	v := float64(d.Microseconds()) / 1000
	return &v
}

func statsOf(s health.Stats) statsView {
	return statsView{Calls: s.Calls, Succeeded: s.Succeeded, FailedDefinitive: s.FailedDefinitive, FailedCounted: s.FailedCounted,
		Unknown: s.Unknown, SuccessRate: s.SuccessRate, UnknownRate: s.UnknownRate,
		FirstAnswerP50Ms: ms(s.FirstAnswerP50, s.FirstAnswers), FirstAnswerP95Ms: ms(s.FirstAnswerP95, s.FirstAnswers),
		FinalP50Ms: ms(s.FinalP50, s.Finals), FinalP95Ms: ms(s.FinalP95, s.Finals), FirstAnswers: s.FirstAnswers, Finals: s.Finals}
}

type routeHealthView struct {
	BankMiddleware string     `json:"bank_middleware"`
	Rail           string     `json:"rail"`
	State          string     `json:"state"`
	StateSince     *time.Time `json:"state_since,omitempty"`
	StateReason    string     `json:"state_reason,omitempty"`
	Breaker        string     `json:"breaker"`
	Drained        bool       `json:"drained"`
	DrainedBy      string     `json:"drained_by,omitempty"`
	DrainReason    string     `json:"drain_reason,omitempty"`
	DrainedAt      *time.Time `json:"drained_at,omitempty"`
	Window         statsView  `json:"window"`
	Day            statsView  `json:"day"`
	// Usage and Pricing (orchestrator O3.1): route_usage_daily today and
	// this month (WIB), and the route's fee schedule (absent: unpriced).
	Usage   health.Usage      `json:"usage"`
	Pricing *pricing.Schedule `json:"pricing,omitempty"`
	// Quota (orchestrator O5.6): the route's daily cap (absent: none).
	Quota *routing.Quota `json:"quota,omitempty"`
}

// GET /routes/health (orchestrator T§11.1, O1.4): every route's state, its
// breaker, and its rates and latencies over MOM_HEALTH_WINDOW and 24 hours,
// from this instance's snapshot, whether an operator drained it (O2.2), and
// its usage and fee schedule (O3.1), and its daily quota (O5.6).
func (h *handlers) routesHealth(c *gin.Context) {
	breakers := map[[2]string]string{}
	if h.breakers != nil {
		rows, err := h.breakers.List(c.Request.Context())
		if err != nil {
			_ = c.Error(err)
			coreapi.AbortError(c, http.StatusServiceUnavailable, "unavailable", "money-out-middleware temporarily unavailable")
			return
		}
		for _, r := range rows {
			breakers[[2]string{r.BankMiddleware, r.Rail}] = string(r.State)
		}
	}
	all := h.routeHealth.All()
	out := make([]routeHealthView, 0, len(all))
	for _, r := range all {
		v := routeHealthView{BankMiddleware: r.BankMiddleware, Rail: r.Rail, State: string(r.State), StateReason: r.StateReason,
			Breaker: string(breaker.Closed), Window: statsOf(r.Window), Day: statsOf(r.Day), Usage: r.Usage, Pricing: r.Pricing, Quota: r.Quota}
		if !r.StateSince.IsZero() {
			v.StateSince = &r.StateSince
		}
		if b, ok := breakers[[2]string{r.BankMiddleware, r.Rail}]; ok {
			v.Breaker = b
		}
		if r.Drained {
			v.Drained, v.DrainedBy, v.DrainReason = true, r.DrainedBy, r.DrainReason
			if !r.DrainedAt.IsZero() {
				v.DrainedAt = &r.DrainedAt
			}
		}
		out = append(out, v)
	}
	var refreshed *time.Time
	if t := h.routeHealth.LoadedAt(); !t.IsZero() {
		refreshed = &t
	}
	body := gin.H{"routes": out, "window": h.routeHealth.Thresholds().Window.String(), "refreshed_at": refreshed}
	// Orchestrator O6.1: each class's routes in its hours and those not down,
	// what money-out-single-route alerts on.
	if cr, ok := h.routeHealth.(interface{ Classes() []health.ClassCoverage }); ok {
		classes := []classCoverageView{}
		for _, cc := range cr.Classes() {
			status := cc.Status()
			if status == "" {
				status = "ok"
			}
			classes = append(classes, classCoverageView{ClassCoverage: cc, Status: status})
		}
		body["classes"] = classes
	}
	c.JSON(http.StatusOK, body)
}

// classCoverageView is one class on GET /routes/health (O6.1): status ok
// while it has two routes up or none open (outside its hours), else
// single_route or no_route.
type classCoverageView struct {
	health.ClassCoverage
	Status string `json:"status"`
}

// maxSLASpan bounds GET /sla's period: it scans the transfers received in it.
const maxSLASpan = 31 * 24 * time.Hour

func parseInstant(s string) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// GET /sla?class=&from=&to= (T§11.1, O1.4): SLI-1 to SLI-5 (O3.1) of the transfers
// received in [from, to), per class, with the routes each class used.
// from and to are RFC 3339 or a date (UTC midnight); by default the last
// 24 hours.
func (h *handlers) slaReport(c *gin.Context) {
	bad := func(msg string) { coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", msg) }
	class := c.Query("class")
	if class != "" && !slices.Contains(contract.ServiceClasses, class) {
		bad("class must be one of instant, standard, high_value")
		return
	}
	to := time.Now().UTC()
	if v := c.Query("to"); v != "" {
		t, ok := parseInstant(v)
		if !ok {
			bad("to must be an RFC 3339 time or a date")
			return
		}
		to = t
	}
	from := to.Add(-24 * time.Hour)
	if v := c.Query("from"); v != "" {
		t, ok := parseInstant(v)
		if !ok {
			bad("from must be an RFC 3339 time or a date")
			return
		}
		from = t
	}
	switch {
	case !from.Before(to):
		bad("from must be before to")
		return
	case to.Sub(from) > maxSLASpan:
		bad("the period can be at most 31 days")
		return
	}
	rows, err := h.sla.SLA(c.Request.Context(), class, from, to)
	if err != nil {
		_ = c.Error(err)
		coreapi.AbortError(c, http.StatusServiceUnavailable, "unavailable", "money-out-middleware temporarily unavailable")
		return
	}
	if rows == nil {
		rows = []repository.SLAClass{}
	}
	c.JSON(http.StatusOK, gin.H{"from": from, "to": to, "classes": rows})
}
