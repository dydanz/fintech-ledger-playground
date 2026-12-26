package api

import (
	"context"
	"log/slog"

	"github.com/gin-gonic/gin"

	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/service"
)

type LedgerDeps struct {
	Logger         *slog.Logger
	Ledger         *service.LedgerService
	Ops            *service.OpsReader // read-only ops routes; nil leaves them out
	Clients        *Clients
	Guard          *guard.Guard                    // iam-api's sessions and access sets, for /api/v1/ledger; nil leaves those routes out
	Ready          func(ctx context.Context) error // dependency check for /readyz
	TrustedProxies []string                        // nil: ignore X-Forwarded-For
	Admission      *Admission                      // cap on requests in flight (#280); nil: none
}

// NewLedgerRouter serves ledger-api. /internal/v1 is for trusted services
// only: bind it to the internal network (mTLS in production, TRD §6.1).
// /api/v1/ledger is for end users: each route is checked by the guard
// against iam-api's sessions and the user's access set.
func NewLedgerRouter(d LedgerDeps) (*gin.Engine, error) {
	r, err := newEngine(d.Logger, d.TrustedProxies, d.Ready)
	if err != nil {
		return nil, err
	}

	h := &LedgerHandlers{ledger: d.Ledger}
	need := d.Clients.Require
	// The cap comes before client auth and the guard: a refused request
	// costs no token check, no Redis call and no body read.
	var admit []gin.HandlerFunc
	if d.Admission != nil {
		admit = append(admit, d.Admission.Handler())
	}

	internal := r.Group("/internal/v1", admit...)
	{
		internal.POST("/accounts", need("account_open"), h.OpenAccount)
		if d.Ops != nil {
			ops := &opsHandlers{ops: d.Ops, LedgerHandlers: h}
			internal.GET("/accounts", need("read"), ops.Accounts) // ?user_id= keeps FindAccount
			internal.GET("/accounts/:account_id/events", need("read"), ops.AccountEvents)
			internal.GET("/accounts/:account_id/transactions", need("read"), ops.AccountTransactions)
			internal.GET("/transactions", need("read"), ops.Transactions)
			internal.GET("/transactions/:transaction_id/detail", need("read"), ops.TransactionDetail)
			internal.GET("/stats", need("read"), ops.Stats)
		} else {
			internal.GET("/accounts", need("read"), h.FindAccount)
		}
		internal.GET("/accounts/:account_id", need("read"), h.GetAccount)
		internal.POST("/accounts/:account_id/ledgers", need("account_open"), h.OpenLedger)
		internal.POST("/accounts/:account_id/credits", need("credit"), h.Credit)
		internal.POST("/accounts/:account_id/debits", need("debit"), h.Debit)
		internal.POST("/accounts/:account_id/freeze", need("freeze"), h.Freeze)
		internal.POST("/accounts/:account_id/unfreeze", need("unfreeze"), h.Unfreeze)
		internal.GET("/transactions/:transaction_id", need("read"), h.GetTransaction)
		internal.POST("/transactions/:transaction_id/void", need("void"), h.Void)
	}

	// Without a guard the user routes aren't served at all: closed, never
	// open. TestLedgerUserRoutesBehindTheGuard walks them.
	if d.Guard != nil {
		user := r.Group("/api/v1/ledger", admit...)
		user.GET("/account", d.Guard.Require("ledger.my_account.read"), h.MyAccount)
		user.GET("/transactions", d.Guard.Require("ledger.my_transactions.list"), h.MyTransactions)
		user.GET("/transactions/:transaction_id", d.Guard.Require("ledger.my_transactions.get"), h.MyTransaction)
	}
	return r, nil
}
