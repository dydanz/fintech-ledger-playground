package recon_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/recon"
)

func TestHTTPCore(t *testing.T) {
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, path = r.Header.Get("Authorization"), r.URL.Path
		switch r.URL.Path {
		case "/internal/v1/transactions/tx-1":
			_, _ = w.Write([]byte(`{"transaction":{"id":"tx-1","type":"VOID","status":"SETTLED","amount":750965,"currency":"IDR",
				"reference":"t-1","original_transaction_id":"tx-0","account_id":"a","trace_id":"x"}}`))
		case "/internal/v1/transactions/tx-404":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	c := recon.NewHTTPCore(srv.URL+"/", "dev-money-out-token", time.Second)
	got, err := c.Transaction(context.Background(), "tx-1")
	want := recon.CoreTransaction{ID: "tx-1", Type: "VOID", Status: "SETTLED", Amount: 750965, Currency: "IDR", Reference: "t-1", OriginalTransactionID: "tx-0"}
	if err != nil || got != want || auth != "Bearer dev-money-out-token" || path != "/internal/v1/transactions/tx-1" {
		t.Fatalf("got %+v, %v (auth %q path %q)", got, err, auth, path)
	}
	if _, err := c.Transaction(context.Background(), "tx-404"); !errors.Is(err, recon.ErrCoreNotFound) {
		t.Fatalf("404: %v", err)
	}
	if _, err := c.Transaction(context.Background(), "tx-503"); err == nil || errors.Is(err, recon.ErrCoreNotFound) {
		t.Fatalf("503: %v", err)
	}
}
