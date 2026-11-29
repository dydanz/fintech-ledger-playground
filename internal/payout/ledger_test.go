package payout_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/payout"
)

func TestLedgerDebitRequest(t *testing.T) {
	var got *http.Request
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"transaction":{"id":"`+debitID+`","status":"SETTLED","amount":2500000}}`)
	}))
	defer srv.Close()
	l := payout.NewHTTPLedger(srv.URL+"/", "dev-payout-token", time.Second)
	a, err := l.Debit(context.Background(), payout.DebitCall{AccountID: accountID, Amount: 2_500_000, Currency: "IDR",
		TransferID: transferID, TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"})
	if err != nil {
		t.Fatal(err)
	}
	if a != (payout.Answer{HTTPStatus: 201, TransactionID: debitID, TransactionStatus: "SETTLED"}) {
		t.Fatalf("answer = %+v", a)
	}
	if got.Method != http.MethodPost || got.URL.Path != "/internal/v1/accounts/"+accountID+"/debits" ||
		got.Header.Get("Authorization") != "Bearer dev-payout-token" || got.Header.Get("Idempotency-Key") != "payout:"+transferID ||
		!strings.HasPrefix(got.Header.Get("traceparent"), "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatalf("request: %s %s %v", got.Method, got.URL.Path, got.Header)
	}
	want := map[string]any{"amount": 2_500_000.0, "currency": "IDR", "counterparty": "payout_clearing", "reference": transferID,
		"metadata": map[string]any{"transfer_id": transferID}}
	gb, _ := json.Marshal(body)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("body = %s, want %s", gb, wb)
	}
}

func TestLedgerAnswers(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   payout.Answer
	}{
		{422, `{"error":{"code":"insufficient_funds","message":"x","request_id":"r","transaction_id":"` + debitID + `"}}`,
			payout.Answer{HTTPStatus: 422, Code: "insufficient_funds", TransactionID: debitID}},
		{202, `{"transaction":{"id":"` + debitID + `","status":"PENDING"}}`,
			payout.Answer{HTTPStatus: 202, TransactionID: debitID, TransactionStatus: "PENDING"}},
		{503, `{"error":{"code":"ledger_unavailable"}}`, payout.Answer{HTTPStatus: 503, Code: "ledger_unavailable"}},
		{502, `<html>bad gateway</html>`, payout.Answer{HTTPStatus: 502}},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		}))
		a, err := payout.NewHTTPLedger(srv.URL, "t", time.Second).Debit(context.Background(),
			payout.DebitCall{AccountID: accountID, Amount: 1, Currency: "IDR", TransferID: transferID})
		srv.Close()
		if err != nil || a != c.want {
			t.Errorf("%d: answer = %+v, %v; want %+v", c.status, a, err, c.want)
		}
	}
}

func TestLedgerNoAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close() // nothing listens
	_, err := payout.NewHTTPLedger(url, "t", time.Second).Debit(context.Background(),
		payout.DebitCall{AccountID: accountID, Amount: 1, Currency: "IDR", TransferID: transferID})
	if err == nil || strings.Contains(err.Error(), "dev-payout-token") {
		t.Fatalf("err = %v", err)
	}
}
