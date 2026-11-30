// Package recon holds daily reconciliation's views of the world outside
// money-out-middleware's database (spec/money-out TRD §8): the core's
// transactions through ledger-api, a Kafka topic read from a point in time,
// and the bank statement hook. The reconciler itself is service.Reconciler.
package recon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// CoreTransaction is the part of a core transaction reconciliation compares
// (ledger-api GET /internal/v1/transactions/{id}).
type CoreTransaction struct {
	ID                    string `json:"id"`
	Type                  string `json:"type"`
	Status                string `json:"status"`
	Amount                int64  `json:"amount"`
	Currency              string `json:"currency"`
	Reference             string `json:"reference"`
	OriginalTransactionID string `json:"original_transaction_id"`
}

// ErrCoreNotFound is a core transaction that doesn't exist.
var ErrCoreNotFound = errors.New("recon: core transaction not found")

// CoreReader reads core transactions.
type CoreReader interface {
	Transaction(ctx context.Context, id string) (CoreTransaction, error)
}

// HTTPCore reads them from ledger-api as client money-out (read only, T§8 #2).
type HTTPCore struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewHTTPCore(baseURL, token string, timeout time.Duration) *HTTPCore {
	return &HTTPCore{baseURL: strings.TrimRight(baseURL, "/"), token: token, http: &http.Client{Timeout: timeout}}
}

func (c *HTTPCore) Transaction(ctx context.Context, id string) (CoreTransaction, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/internal/v1/transactions/"+id, nil)
	if err != nil {
		return CoreTransaction{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return CoreTransaction{}, fmt.Errorf("ledger-api get transaction: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return CoreTransaction{}, ErrCoreNotFound
	default:
		return CoreTransaction{}, fmt.Errorf("ledger-api get transaction: HTTP %d", resp.StatusCode)
	}
	var b struct {
		Transaction CoreTransaction `json:"transaction"`
	}
	if err := json.Unmarshal(raw, &b); err != nil || b.Transaction.ID == "" {
		return CoreTransaction{}, fmt.Errorf("ledger-api get transaction: unreadable body")
	}
	return b.Transaction, nil
}

// Record is one Kafka record read by a TopicReader.
type Record struct {
	Key       string
	Value     []byte
	Timestamp time.Time
}

// TopicReader reads a topic's records from a point in time up to its end
// when the read started, outside any consumer group.
type TopicReader interface {
	Read(ctx context.Context, topic string, from time.Time, fn func(Record) error) error
}

// StatementLine is one line of a bank statement or mutation file.
type StatementLine struct {
	BankReference string
	Amount        int64
	Currency      string
	BookedAt      time.Time
}

// StatementSource is a bank middleware's statement for a business date (T§8
// #5, P§3.7 #5): to match against bank statements or mutation files later.
//
// TODO(statements): no implementation. None of the four bank contracts
// defines a statement or mutation-file API, and P§3.7 says not to invent
// one. A bank middleware that gets one implements this interface, and the
// reconciler's fifth check matches its lines against the attempts'
// bank_reference and amount. Until then that check reports
// "not_implemented".
type StatementSource interface {
	Statement(ctx context.Context, bankMiddleware string, businessDate time.Time) ([]StatementLine, error)
}
