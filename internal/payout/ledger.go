package payout

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// DebitCall is one debit of a payout through ledger-api.
type DebitCall struct {
	AccountID  string
	Amount     int64
	Currency   string
	TransferID string
	TraceID    string
}

// Answer is what ledger-api answered. A transport failure is an error instead.
type Answer struct {
	HTTPStatus        int
	Code              string // error.code on a non-2xx
	TransactionID     string // transaction.id, or error.transaction_id on a recorded refusal
	TransactionStatus string // transaction.status on 201 / 202
}

// VoidCall voids a payout's debit.
type VoidCall struct {
	DebitTransactionID string
	TransferID         string
	TraceID            string
}

// Ledger is ledger-api's internal API, as client payout.
type Ledger interface {
	Debit(ctx context.Context, c DebitCall) (Answer, error)
	Void(ctx context.Context, c VoidCall) (Answer, error)
}

// HTTPLedger calls ledger-api with the payout client's token.
type HTTPLedger struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewHTTPLedger(baseURL, token string, timeout time.Duration) *HTTPLedger {
	return &HTTPLedger{baseURL: strings.TrimRight(baseURL, "/"), token: token, http: &http.Client{Timeout: timeout}}
}

// DebitKey is the debit's Idempotency-Key (T§2.3): every retry of a payout's
// debit reuses it, so the core makes it once.
func DebitKey(transferID string) string { return "payout:" + transferID }

// Debit debits the account into payout_clearing, with reference = transfer_id
// and metadata.transfer_id, so the core's journal names the transfer (P§3.4a #2).
func (l *HTTPLedger) Debit(ctx context.Context, c DebitCall) (Answer, error) {
	body, err := json.Marshal(map[string]any{"amount": c.Amount, "currency": c.Currency, "counterparty": ClearingLedger,
		"reference": c.TransferID, "metadata": map[string]string{"transfer_id": c.TransferID}})
	if err != nil {
		return Answer{}, err
	}
	return l.post(ctx, "/internal/v1/accounts/"+c.AccountID+"/debits", DebitKey(c.TransferID), c.TraceID, body)
}

// ReleaseKey is the void's Idempotency-Key (T§2.3): a redelivered FAILED
// result replays the void instead of making another.
func ReleaseKey(transferID string) string { return "payout-release:" + transferID }

// Void voids the payout's debit, which gives the account its money back
// (H1). The reason, stored as the void's reference, is the transfer_id, so
// both of the transfer's core entries carry it.
func (l *HTTPLedger) Void(ctx context.Context, c VoidCall) (Answer, error) {
	body, err := json.Marshal(map[string]string{"reason": c.TransferID})
	if err != nil {
		return Answer{}, err
	}
	return l.post(ctx, "/internal/v1/transactions/"+c.DebitTransactionID+"/void", ReleaseKey(c.TransferID), c.TraceID, body)
}

func (l *HTTPLedger) post(ctx context.Context, path, key, traceID string, body []byte) (Answer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+l.token)
	req.Header.Set("Idempotency-Key", key)
	if tp := traceparent(traceID); tp != "" {
		req.Header.Set("traceparent", tp)
	}
	resp, err := l.http.Do(req)
	if err != nil {
		return Answer{}, fmt.Errorf("ledger-api %s: %w", path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var b struct {
		Transaction struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"transaction"`
		Error struct {
			Code          string `json:"code"`
			TransactionID string `json:"transaction_id"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &b) // an unreadable body leaves only the status
	a := Answer{HTTPStatus: resp.StatusCode, Code: b.Error.Code, TransactionID: b.Transaction.ID, TransactionStatus: b.Transaction.Status}
	if a.TransactionID == "" {
		a.TransactionID = b.Error.TransactionID
	}
	return a, nil
}

// traceparent continues traceID with a new span ("" if traceID isn't 32 hex).
func traceparent(traceID string) string {
	if _, err := hex.DecodeString(traceID); err != nil || len(traceID) != 32 {
		return ""
	}
	span := make([]byte, 8)
	_, _ = rand.Read(span)
	return "00-" + traceID + "-" + hex.EncodeToString(span) + "-01"
}
