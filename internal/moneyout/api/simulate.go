package api

import (
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	coreapi "fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/api/reqctx"
	"fintech-ledger-playground/internal/moneyout/contract"
	"fintech-ledger-playground/internal/moneyout/routing"
)

// RouteChains is the live routing (routing.Watcher): each engine's chain.
type RouteChains interface {
	ChainFor(routing.Mode) *routing.Chain
}

// Simulator answers POST /routing/simulate (orchestrator O2.5): what the
// engine v2 would decide for a transfer, with the live routing.yaml or a
// candidate one, against the instance's live health snapshot and breakers.
type Simulator struct {
	Routes RouteChains
	Deps   routing.Deps // the live health and breakers, for a candidate config
}

// maxSimulateBody bounds the request: a routing.yaml is a few KB.
const maxSimulateBody = 256 << 10

var simBankCode = regexp.MustCompile(`^[0-9]{3}$`)

type simulateRequest struct {
	Transfer struct {
		TransferID   string                `json:"transfer_id"` // only for the tie-break hash; "" is fine
		Amount       contract.Amount       `json:"amount"`
		BankCode     string                `json:"bank_code"`
		ServiceClass string                `json:"service_class"` // "": derived from the amount, as at intake
		ClientID     string                `json:"client_id"`     // the client whose policies apply (O4.2); "": none
		RoutingHint  *contract.RoutingHint `json:"routing_hint"`  // a one-off soft hint (O4.4); null: none
	} `json:"transfer"`
	At          *time.Time `json:"at"`           // default now
	RoutingYAML string     `json:"routing_yaml"` // default the live file
}

type simulateResponse struct {
	Config   string         `json:"config"` // live or candidate
	At       time.Time      `json:"at"`
	Decision routing.Result `json:"decision"`
}

// simulate is read-only: it routes nothing and writes nothing, so the access
// log is its record (no critical event).
func (h *handlers) simulate(c *gin.Context) {
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxSimulateBody+1))
	if err != nil || len(body) > maxSimulateBody {
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "the body is unreadable or over 256 KiB")
		return
	}
	var req simulateRequest
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "the body isn't a simulate request")
		return
	}
	money, err := req.Transfer.Amount.Money()
	switch {
	case err != nil || money.Amount <= 0:
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "transfer.amount must be a positive amount in a supported currency")
		return
	case !simBankCode.MatchString(req.Transfer.BankCode):
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "transfer.bank_code must be 3 digits")
		return
	case req.Transfer.ServiceClass != "" && !slices.Contains(contract.ServiceClasses, req.Transfer.ServiceClass):
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "transfer.service_class must be instant, standard or high_value")
		return
	}
	chain, which := h.sim.Routes.ChainFor(routing.ModeV2), "live"
	if req.RoutingYAML != "" {
		cand, err := routing.ParseMode([]byte(req.RoutingYAML), h.sim.Deps, routing.ModeV2)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusBadRequest, gin.H{
				"error":    gin.H{"code": "invalid_config", "message": "routing_yaml doesn't parse or validate", "request_id": c.GetString(reqctx.RequestIDKey)},
				"problems": problems(err),
			})
			return
		}
		chain, which = cand, "candidate"
	}
	at := time.Now()
	if req.At != nil {
		at = *req.At
	}
	res := chain.Route(c.Request.Context(), routing.Request{TransferID: req.Transfer.TransferID, Amount: money.Amount,
		Currency: money.Currency, BankCode: req.Transfer.BankCode, Now: at, ServiceClass: req.Transfer.ServiceClass,
		ClientID: req.Transfer.ClientID, Hint: hintOf(req.Transfer.RoutingHint)})
	c.JSON(http.StatusOK, simulateResponse{Config: which, At: at, Decision: res})
}

// problems are a config error's every problem: routing's validation joins
// them, one per line.
func problems(err error) []string {
	var out []string
	for _, l := range strings.Split(err.Error(), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// hintOf is the bank middleware a simulated transfer's routing_hint names,
// "" without one (O4.4).
func hintOf(h *contract.RoutingHint) string {
	if h == nil {
		return ""
	}
	return h.PreferBankMiddleware
}
