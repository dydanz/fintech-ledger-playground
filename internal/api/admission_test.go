package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"fintech-ledger-playground/internal/api"
	"fintech-ledger-playground/internal/iam/guard"
	"fintech-ledger-playground/internal/logger"
	"fintech-ledger-playground/internal/repository"
	"fintech-ledger-playground/internal/service"
)

// heldStore holds every GetAccount until release is closed, so the requests
// that reach it keep their admission slots.
type heldStore struct {
	emptyStore
	entered chan struct{}
	release chan struct{}
}

func (s heldStore) GetAccount(ctx context.Context, id string) (repository.AccountRecord, error) {
	s.entered <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return repository.AccountRecord{}, repository.ErrNotFound
}

func newAdmissionRouter(t *testing.T, store service.LedgerStore, limit int, wait time.Duration) (*gin.Engine, *bytes.Buffer) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc, err := service.NewLedgerService(store, service.LedgerConfig{Currencies: []string{"IDR"}, MaxAmount: 1_000_000_000_000,
		ProcessTimeout: 2 * time.Second, IdempotencyTTL: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	t.Cleanup(func() { rdb.Close() })
	logs := &bytes.Buffer{}
	r, err := api.NewLedgerRouter(api.LedgerDeps{Logger: logger.New(&syncWriter{w: logs}, slog.LevelDebug, "ledger-api"), Ledger: svc,
		Clients: api.NewClients(testClients()), Guard: guard.New(rdb), Ready: func(context.Context) error { return nil },
		Admission: api.NewAdmission(limit, wait, "ledger.admission")})
	if err != nil {
		t.Fatal(err)
	}
	return r, logs
}

// syncWriter lets the held requests' goroutines log into one buffer.
type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func getAccount(r http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+payToken)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func admissionEvents(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range logRecords(t, buf) {
		if r["event"] == "ledger.admission" {
			out = append(out, r)
		}
	}
	return out
}

// #280: with every slot taken, a request waits LEDGER_ADMIT_WAIT and gets
// 503 overloaded with Retry-After, without reaching the service; the
// shedding is logged once when it starts and once when it ends; /healthz
// and /readyz aren't capped.
func TestAdmissionRefusesOverTheCap(t *testing.T) {
	const acct = "/internal/v1/accounts/0b7e1f4c-6d3a-4f0e-9a51-2c8d7e6f5a41"
	store := heldStore{entered: make(chan struct{}, 2), release: make(chan struct{})}
	r, logs := newAdmissionRouter(t, store, 2, 50*time.Millisecond)

	var held sync.WaitGroup
	for range 2 {
		held.Add(1)
		go func() { defer held.Done(); getAccount(r, acct) }()
	}
	for range 2 {
		<-store.entered // both slots taken, inside the service
	}

	for i := range 2 {
		start := time.Now()
		w := getAccount(r, acct)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("refusal %d: status %d, want 503: %s", i, w.Code, w.Body)
		}
		if waited := time.Since(start); waited < 50*time.Millisecond {
			t.Fatalf("refusal %d came after %v, want at least the 50 ms wait", i, waited)
		}
		var body struct {
			Error struct{ Code string } `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error.Code != "overloaded" {
			t.Fatalf("refusal %d: body %s, want code overloaded", i, w.Body)
		}
		if got := w.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("refusal %d: Retry-After %q, want 1", i, got)
		}
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		if w := getAccount(r, path); w.Code != http.StatusOK {
			t.Fatalf("%s while shedding: %d, want 200", path, w.Code)
		}
	}

	// Each refusal is in the access log, marked so the dashboard can count
	// it apart from the service's own 503s.
	marked := 0
	for _, rec := range logRecords(t, logs) {
		if rec["message"] == "http_request" && rec["status"] == float64(503) {
			if rec["error"] != "Error #01: overloaded: too many requests in flight\n" || rec["route"] != "/internal/v1/accounts/:account_id" {
				t.Fatalf("refusal's access log line: %v", rec)
			}
			marked++
		}
	}
	if marked != 2 {
		t.Fatalf("got %d marked 503s in the access log, want 2", marked)
	}

	ev := admissionEvents(t, logs)
	if len(ev) != 1 {
		t.Fatalf("got %d ledger.admission records after two refusals, want 1 (the start): %v", len(ev), ev)
	}
	if ev[0]["outcome"] != "failure" || ev[0]["reason"] != "overloaded" || ev[0]["level"] != "warn" ||
		ev[0]["limit"] != float64(2) || ev[0]["wait_ms"] != float64(50) {
		t.Fatalf("start record: %v", ev[0])
	}

	close(store.release)
	held.Wait()
	// An admission within a second of the last refusal doesn't end it yet.
	if w := getAccount(r, acct); w.Code != http.StatusNotFound {
		t.Fatalf("after release: %d, want 404 from the service", w.Code)
	}
	if n := len(admissionEvents(t, logs)); n != 1 {
		t.Fatalf("got %d ledger.admission records right after the refusals, want still 1", n)
	}
	time.Sleep(1100 * time.Millisecond)
	if w := getAccount(r, acct); w.Code != http.StatusNotFound {
		t.Fatalf("a second later: %d, want 404", w.Code)
	}
	ev = admissionEvents(t, logs)
	if len(ev) != 2 {
		t.Fatalf("got %d ledger.admission records, want 2 (start, end): %v", len(ev), ev)
	}
	if ev[1]["outcome"] != "success" || ev[1]["level"] != "info" || ev[1]["refused"] != float64(2) || ev[1]["reason"] != nil {
		t.Fatalf("end record: %v", ev[1])
	}
	if d, _ := ev[1]["duration_ms"].(float64); d <= 0 {
		t.Fatalf("end record duration_ms %v, want > 0", ev[1]["duration_ms"])
	}
}

// A request whose client leaves while it waits isn't answered or counted.
func TestAdmissionWaitEndsWithTheClient(t *testing.T) {
	const acct = "/internal/v1/accounts/0b7e1f4c-6d3a-4f0e-9a51-2c8d7e6f5a41"
	store := heldStore{entered: make(chan struct{}, 1), release: make(chan struct{})}
	r, logs := newAdmissionRouter(t, store, 1, time.Minute)
	done := make(chan struct{})
	go func() { defer close(done); getAccount(r, acct) }()
	<-store.entered

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, acct, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+payToken)
	w := httptest.NewRecorder()
	served := make(chan struct{})
	go func() { defer close(served); r.ServeHTTP(w, req) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting request didn't end with its client")
	}
	if w.Code == http.StatusServiceUnavailable {
		t.Fatalf("a request whose client left got a 503: %s", w.Body)
	}
	if ev := admissionEvents(t, logs); len(ev) != 0 {
		t.Fatalf("a client that left was counted as a refusal: %v", ev)
	}
	close(store.release)
	<-done
}

// LEDGER_MAX_IN_FLIGHT=0 turns the cap off.
func TestAdmissionOff(t *testing.T) {
	a := api.NewAdmission(0, time.Second, "ledger.admission")
	if a.Limit() != 0 {
		t.Fatalf("limit %d, want 0", a.Limit())
	}
	store := heldStore{entered: make(chan struct{}, 8), release: make(chan struct{})}
	r, _ := newAdmissionRouter(t, store, 0, 0)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); getAccount(r, "/internal/v1/accounts/0b7e1f4c-6d3a-4f0e-9a51-2c8d7e6f5a41") }()
	}
	for range 8 {
		<-store.entered // all 8 inside at once
	}
	close(store.release)
	wg.Wait()
}
