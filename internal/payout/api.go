package payout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	coreapi "fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/config"
	moapi "fintech-ledger-playground/internal/moneyout/api"
	"fintech-ledger-playground/internal/moneyout/contract"
)

type Deps struct {
	Logger         *slog.Logger
	Service        *Service
	Clients        []config.MoneyOutClient // PAYOUT_CLIENTS: required
	Ready          func(ctx context.Context) error
	TrustedProxies []string
}

// NewRouter serves payout-adapter's internal API on the repo's base engine.
// Like ledger-api's /internal/v1, it is for trusted services on the internal
// network only.
func NewRouter(d Deps) (*gin.Engine, error) {
	if len(d.Clients) == 0 {
		return nil, errors.New("payout api: no clients configured")
	}
	r, err := coreapi.NewBaseEngine(d.Logger, d.TrustedProxies, d.Ready)
	if err != nil {
		return nil, err
	}
	h := &handlers{svc: d.Service}
	g := r.Group("/internal/v1", moapi.RequireClient(d.Clients, "payout.client_auth", "payout-adapter"))
	g.POST("/payouts", h.create)
	g.GET("/payouts/:transfer_id", h.get)
	return r, nil
}

type handlers struct{ svc *Service }

type createBody struct {
	TransferID  string               `json:"transfer_id"`
	AccountID   string               `json:"account_id"`
	Amount      int64                `json:"amount"`
	Currency    string               `json:"currency"`
	Beneficiary contract.Beneficiary `json:"beneficiary"`
	Metadata    json.RawMessage      `json:"metadata,omitempty"`
	// ServiceClass is optional (O1.2): instant, standard or high_value.
	ServiceClass string `json:"service_class,omitempty"`
	// RoutingHint is optional (O4.4): a soft preference for one bank
	// middleware, only for clients in PAYOUT_ROUTE_HINT_CLIENTS.
	RoutingHint *contract.RoutingHint `json:"routing_hint,omitempty"`
}

// View is a payout as the API shows it. It has no beneficiary account
// number: the caller sent it, and it isn't echoed.
type View struct {
	TransferID        string    `json:"transfer_id"`
	AccountID         string    `json:"account_id"`
	Amount            int64     `json:"amount"`
	Currency          string    `json:"currency"`
	Stage             Stage     `json:"stage"`
	CoreTransactionID string    `json:"core_transaction_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func view(p Payout) View {
	return View{TransferID: p.TransferID, AccountID: p.AccountID, Amount: p.Amount, Currency: p.Currency, Stage: p.Stage,
		CoreTransactionID: p.DebitTransactionID, CreatedAt: p.CreatedAt.UTC(), UpdatedAt: p.UpdatedAt.UTC()}
}

func (h *handlers) create(c *gin.Context) {
	raw, err := io.ReadAll(c.Request.Body)
	var b createBody
	if err == nil {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err = d.Decode(&b); err == nil && d.More() {
			err = errors.New("trailing data")
		}
	}
	if err != nil {
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", "request body must be a single JSON object with known fields")
		return
	}
	r := Request{ClientID: c.GetString(coreapi.ClientIDKey), TransferID: b.TransferID,
		AccountID: b.AccountID, Amount: b.Amount, Currency: b.Currency, Beneficiary: b.Beneficiary, Metadata: b.Metadata,
		ServiceClass: b.ServiceClass, TraceID: c.GetString("trace_id")}
	if b.RoutingHint != nil {
		r.RoutingHint, r.HintGiven = b.RoutingHint.PreferBankMiddleware, true
	}
	p, _, err := h.svc.Request(c.Request.Context(), r)
	switch {
	case errors.Is(err, ErrInvalid):
		coreapi.AbortError(c, http.StatusBadRequest, "invalid_input", err.Error())
		return
	case errors.Is(err, ErrConflict):
		coreapi.AbortError(c, http.StatusConflict, "transfer_id_reused", "transfer_id was already used with a different request")
		return
	case err != nil:
		coreapi.AbortError(c, http.StatusServiceUnavailable, "payout_unavailable", "payout temporarily unavailable; retry with the same transfer_id")
		return
	}
	respond(c, p)
}

func respond(c *gin.Context, p Payout) {
	switch p.Stage {
	case StageRefused: // the core's refusal, as the core gave it
		coreapi.AbortError(c, p.RefusalStatus, p.RefusalCode, "the core refused the debit; nothing was sent")
	case StageDebiting:
		c.Header("Location", "/internal/v1/payouts/"+p.TransferID)
		c.JSON(http.StatusAccepted, gin.H{"payout": view(p)})
	default:
		c.JSON(http.StatusCreated, gin.H{"payout": view(p)})
	}
}

func (h *handlers) get(c *gin.Context) {
	id := c.Param("transfer_id")
	if !uuidPattern.MatchString(id) {
		coreapi.AbortError(c, http.StatusNotFound, "payout_not_found", "payout not found")
		return
	}
	p, err := h.svc.Get(c.Request.Context(), id)
	switch {
	case errors.Is(err, ErrNotFound) || (err == nil && p.ClientID != c.GetString(coreapi.ClientIDKey)):
		// Another client's payout is not found, not forbidden: its existence isn't disclosed.
		coreapi.AbortError(c, http.StatusNotFound, "payout_not_found", "payout not found")
		return
	case err != nil:
		_ = c.Error(err)
		coreapi.AbortError(c, http.StatusServiceUnavailable, "payout_unavailable", "payout temporarily unavailable")
		return
	}
	v := gin.H{"payout": view(p)}
	if p.Stage == StageRefused {
		v["refusal"] = gin.H{"status": p.RefusalStatus, "code": p.RefusalCode}
	}
	c.JSON(http.StatusOK, v)
}
