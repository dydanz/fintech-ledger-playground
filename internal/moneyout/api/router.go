// Package api is money-out-middleware's read-only operational HTTP API
// (P§3.6), on the repo's shared base engine.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"

	coreapi "fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/config"
	"fintech-ledger-playground/internal/ledger"
	"fintech-ledger-playground/internal/moneyout/breaker"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/health"
	"fintech-ledger-playground/internal/moneyout/repository"
)

// TransferReader reads a transfer and its attempts.
type TransferReader interface {
	GetTransfer(ctx context.Context, id string) (repository.Transfer, []repository.Attempt, error)
}

type Deps struct {
	Logger         *slog.Logger
	Transfers      TransferReader
	Ready          func(ctx context.Context) error // the database, for /readyz
	TrustedProxies []string
	Clients        []config.MoneyOutClient // MOM_CLIENTS: required, every ops route needs one
	Breakers       BreakerLister           // nil: no breakers yet, all CLOSED
	Pairs          func() [][2]string      // every (bank_middleware, rail) the routing knows
	Recon          ReconReader             // nil: no reconciliation route
	Health         HealthReader            // nil: no GET /routes/health (O1.4)
	SLA            SLAReader               // nil: no GET /sla (O1.4)
	Simulator      *Simulator              // nil: no POST /routing/simulate (O2.5)
}

// HealthReader is the route health snapshot (health.Snapshot).
type HealthReader interface {
	All() []health.RouteHealth
	LoadedAt() time.Time
	Thresholds() health.Thresholds
}

// SLAReader computes the SLA indicators (repository.Store).
type SLAReader interface {
	SLA(ctx context.Context, class string, from, to time.Time) ([]repository.SLAClass, error)
}

// ReconReader reads a business date's reconciliation (repository.Store).
type ReconReader interface {
	LatestReconRun(ctx context.Context, date time.Time) (repository.ReconRun, []repository.ReconException, error)
}

// BreakerLister reads the circuit breakers (service.Breakers).
type BreakerLister interface {
	List(ctx context.Context) ([]breaker.Row, error)
}

func NewRouter(d Deps) (*gin.Engine, error) {
	if len(d.Clients) == 0 {
		return nil, errors.New("moneyout api: no clients configured")
	}
	r, err := coreapi.NewBaseEngine(d.Logger, d.TrustedProxies, d.Ready)
	if err != nil {
		return nil, err
	}
	h := &handlers{transfers: d.Transfers, breakers: d.Breakers, pairs: d.Pairs, recon: d.Recon, routeHealth: d.Health, sla: d.SLA, sim: d.Simulator}
	ops := r.Group("/", requireClient(d.Clients))
	ops.GET("/transfers/:transfer_id", h.getTransfer)
	ops.GET("/bank-middlewares/health", h.health)
	if d.Recon != nil {
		ops.GET("/reconciliation/:date", h.reconciliation)
	}
	if d.Health != nil {
		ops.GET("/routes/health", h.routesHealth)
	}
	if d.SLA != nil {
		ops.GET("/sla", h.slaReport)
	}
	if d.Simulator != nil {
		ops.POST("/routing/simulate", h.simulate)
	}
	return r, nil
}

type handlers struct {
	sim         *Simulator
	routeHealth HealthReader
	sla         SLAReader
	recon       ReconReader
	transfers   TransferReader
	breakers    BreakerLister
	pairs       func() [][2]string
}

var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type transferView struct {
	TransferID        string               `json:"transfer_id"`
	State             string               `json:"state"`
	Version           int64                `json:"version"`
	Amount            contract.Amount      `json:"amount"`
	Beneficiary       contract.Beneficiary `json:"beneficiary"`
	CoreTransactionID string               `json:"core_transaction_id,omitempty"`
	CoreAck           string               `json:"core_ack"`
	CoreAckEntry      string               `json:"core_ack_entry,omitempty"`          // DEBIT_FINAL or VOID, once done
	CoreAckTxID       string               `json:"core_ack_transaction_id,omitempty"` // that core entry
	CoreAckedAt       *time.Time           `json:"core_acked_at,omitempty"`
	CurrentAttempt    int                  `json:"current_attempt"`
	ReviewReason      string               `json:"review_reason,omitempty"` // why NEEDS_MANUAL_REVIEW
	ClientID          string               `json:"client_id,omitempty"`     // origin.client_id (O1.1)
	RoutingHint       string               `json:"routing_hint,omitempty"`  // origin.routing_hint's bank middleware (O4.4)
	ServiceClass      string               `json:"service_class"`           // asked for, or derived from the amount
	SLADeadline       *time.Time           `json:"sla_deadline,omitempty"`  // nil for a transfer from before O1
	Routing           json.RawMessage      `json:"routing,omitempty"`
	RoutingShadow     json.RawMessage      `json:"routing_shadow,omitempty"` // the engine v2's decision in shadow mode (O2.3)
	RoutingMode       string               `json:"routing_mode,omitempty"`   // v1, shadow or active when routed (O2.3)
	Reroutes          json.RawMessage      `json:"reroutes,omitempty"`       // failovers' re-rankings in active mode (O2.4)
	RequestedAt       time.Time            `json:"requested_at"`
	CreatedAt         time.Time            `json:"created_at"`
	UpdatedAt         time.Time            `json:"updated_at"`
}

type attemptView struct {
	AttemptNo      int       `json:"attempt_no"`
	RequestID      string    `json:"request_id"`
	BankMiddleware string    `json:"bank_middleware"`
	Rail           string    `json:"rail"`
	Status         string    `json:"status"`
	Reason         string    `json:"reason,omitempty"`
	RetryElsewhere bool      `json:"retry_elsewhere"`
	ReachedBank    bool      `json:"reached_bank"`
	BankReference  string    `json:"bank_reference,omitempty"`
	BankRawCode    string    `json:"bank_raw_code,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Cost (orchestrator O3.1): the route's expected fee when the attempt
	// was claimed, and the fee the bank reported (O3.2), in minor units.
	ExpectedCost *int64 `json:"expected_cost,omitempty"`
	ActualFee    *int64 `json:"actual_fee,omitempty"`
	FeeCurrency  string `json:"fee_currency,omitempty"`
}

// GET /transfers/:transfer_id: the current state, the attempts and the
// routing decision.
func (h *handlers) getTransfer(c *gin.Context) {
	id := c.Param("transfer_id")
	if !uuidPattern.MatchString(id) {
		coreapi.AbortError(c, http.StatusNotFound, "transfer_not_found", "transfer not found")
		return
	}
	t, attempts, err := h.transfers.GetTransfer(c.Request.Context(), id)
	if errors.Is(err, repository.ErrNotFound) {
		coreapi.AbortError(c, http.StatusNotFound, "transfer_not_found", "transfer not found")
		return
	}
	if err != nil {
		_ = c.Error(err)
		coreapi.AbortError(c, http.StatusServiceUnavailable, "unavailable", "money-out-middleware temporarily unavailable")
		return
	}
	view := transferView{TransferID: t.ID, State: string(t.State), Version: t.Version,
		Amount:      contract.AmountOf(ledger.Money{Amount: t.Amount, Currency: t.Currency}),
		Beneficiary: contract.Beneficiary{BankCode: t.BankCode, AccountNo: t.AccountNo}, CoreTransactionID: t.CoreTransactionID,
		CoreAck: t.CoreAck, CoreAckEntry: t.CoreAckEntry, CoreAckTxID: t.CoreAckTransactionID, CoreAckedAt: t.CoreAckedAt,
		CurrentAttempt: t.CurrentAttempt, ReviewReason: t.ReviewReason, ClientID: t.ClientID, RoutingHint: t.RoutingHint, ServiceClass: t.ServiceClass,
		SLADeadline: t.SLADeadline, Routing: t.Routing, RoutingShadow: t.RoutingShadow, RoutingMode: t.RoutingMode, Reroutes: t.Reroutes, RequestedAt: t.RequestedAt,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt}
	views := make([]attemptView, 0, len(attempts))
	for _, a := range attempts {
		views = append(views, attemptView{AttemptNo: a.AttemptNo, RequestID: a.RequestID, BankMiddleware: a.BankMiddleware,
			Rail: a.Rail, Status: a.Status, Reason: a.Reason, RetryElsewhere: a.RetryElsewhere, ReachedBank: a.ReachedBank,
			BankReference: a.BankReference, BankRawCode: a.BankRawCode, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt,
			ExpectedCost: a.ExpectedCost, ActualFee: a.ActualFee, FeeCurrency: a.FeeCurrency})
	}
	c.JSON(http.StatusOK, gin.H{"transfer": view, "attempts": views})
}

type breakerView struct {
	BankMiddleware      string     `json:"bank_middleware"`
	Rail                string     `json:"rail"`
	State               string     `json:"state"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	Calls               int        `json:"calls"`    // in the current window
	Failures            int        `json:"failures"` // in the current window
	OpenedAt            *time.Time `json:"opened_at,omitempty"`
	UpdatedAt           *time.Time `json:"updated_at,omitempty"`
}

// GET /bank-middlewares/health: the circuit breaker of every (bank
// middleware, rail) the routing knows (P§3.3, P§3.6).
func (h *handlers) health(c *gin.Context) {
	var rows []breaker.Row
	if h.breakers != nil {
		var err error
		if rows, err = h.breakers.List(c.Request.Context()); err != nil {
			_ = c.Error(err)
			coreapi.AbortError(c, http.StatusServiceUnavailable, "unavailable", "money-out-middleware temporarily unavailable")
			return
		}
	}
	byPair := map[[2]string]breaker.Row{}
	for _, r := range rows {
		byPair[[2]string{r.BankMiddleware, r.Rail}] = r
	}
	var pairs [][2]string
	if h.pairs != nil {
		pairs = h.pairs()
	}
	seen := map[[2]string]bool{}
	out := make([]breakerView, 0, len(pairs))
	add := func(p [2]string) {
		if seen[p] {
			return
		}
		seen[p] = true
		v := breakerView{BankMiddleware: p[0], Rail: p[1], State: string(breaker.Closed)}
		if r, ok := byPair[p]; ok {
			v.State, v.ConsecutiveFailures, v.Calls, v.Failures = string(r.State), r.Consecutive, r.Calls, r.Failures
			if !r.OpenedAt.IsZero() {
				v.OpenedAt = &r.OpenedAt
			}
			if !r.UpdatedAt.IsZero() {
				v.UpdatedAt = &r.UpdatedAt
			}
		}
		out = append(out, v)
	}
	for _, p := range pairs {
		add(p)
	}
	for _, r := range rows { // a breaker for a pair the routing no longer lists
		add([2]string{r.BankMiddleware, r.Rail})
	}
	c.JSON(http.StatusOK, gin.H{"bank_middlewares": out})
}

type reconRunView struct {
	RunID        int64           `json:"run_id"`
	BusinessDate string          `json:"business_date"`
	Trigger      string          `json:"trigger"`
	Status       string          `json:"status"`
	Error        string          `json:"error,omitempty"`
	StartedAt    time.Time       `json:"started_at"`
	FinishedAt   *time.Time      `json:"finished_at,omitempty"`
	Report       json.RawMessage `json:"report,omitempty"` // service.ReconReport
}

type reconExceptionView struct {
	RunID          int64     `json:"run_id"`
	Check          int       `json:"check"`
	Type           string    `json:"type"`
	TransferID     string    `json:"transfer_id"`
	MOMValue       string    `json:"mom_value"`
	ExternalValue  string    `json:"external_value"`
	BankMiddleware string    `json:"bank_middleware,omitempty"`
	Rail           string    `json:"rail,omitempty"`
	AttemptNo      int       `json:"attempt_no,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// GET /reconciliation/:date (YYYY-MM-DD, a WIB business day): the date's
// latest run and every exception raised for it (P§3.7).
func (h *handlers) reconciliation(c *gin.Context) {
	d, err := time.Parse(time.DateOnly, c.Param("date"))
	if err != nil {
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "date must be YYYY-MM-DD")
		return
	}
	run, exs, err := h.recon.LatestReconRun(c.Request.Context(), d)
	if errors.Is(err, repository.ErrReconNotFound) {
		coreapi.AbortError(c, http.StatusNotFound, "recon_not_found", "no reconciliation run for that date")
		return
	}
	if err != nil {
		_ = c.Error(err)
		coreapi.AbortError(c, http.StatusServiceUnavailable, "unavailable", "money-out-middleware temporarily unavailable")
		return
	}
	views := make([]reconExceptionView, 0, len(exs))
	for _, e := range exs {
		views = append(views, reconExceptionView{RunID: e.RunID, Check: e.Check, Type: e.Type, TransferID: e.TransferID, MOMValue: e.MOMValue,
			ExternalValue: e.ExternalValue, BankMiddleware: e.BankMiddleware, Rail: e.Rail, AttemptNo: e.AttemptNo, CreatedAt: e.CreatedAt})
	}
	c.JSON(http.StatusOK, gin.H{"run": reconRunView{RunID: run.ID, BusinessDate: run.BusinessDate.Format(time.DateOnly), Trigger: run.Trigger,
		Status: run.Status, Error: run.Error, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, Report: run.Totals}, "exceptions": views})
}
