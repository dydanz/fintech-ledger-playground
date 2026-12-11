package routing_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fintech-ledger-playground/internal/moneyout/routing"
)

// The golden matrix of Review Focus 5 (orchestrator plan O2.1): every
// combination of config, amount band, beneficiary bank, WIB time and breaker
// state, routed by routing v1 on main at 5201deb and committed in
// testdata/v1-matrix.json. The chain of filters and scorers must give the
// same candidates in the same order, and the same decisions (dropped
// candidates with their rule and reason, in order) for each one.
//
// Regenerate only on purpose, never to make a failure go away:
//
//	go test ./internal/moneyout/routing -run TestV1ConfigSameDecisions -update-golden
var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/v1-matrix.json from the current chain")

const goldenPath = "testdata/v1-matrix.json"

// multiHome has two bank middlewares at the same home bank, a disabled one,
// and intrabank_preference first: its decisions are logged where the rule
// stands, and the order it gives must survive the filters after it.
const multiHome = `
version: 1
currency: IDR
rail_order: [INTRABANK, BIFAST, RTOL, SKNBI, RTGS]
bank_middlewares:
  - {name: bmw-a, rails: [INTRABANK, BIFAST, RTOL], home_bank: "008"}
  - {name: bmw-b, rails: [INTRABANK], home_bank: "014"}
  - {name: bmw-c, rails: [BIFAST]}
  - {name: bmw-d, rails: [INTRABANK, BIFAST, SKNBI, RTGS], home_bank: "008"}
  - {name: bmw-e, rails: [BIFAST, RTOL], enabled: false}
limits:
  BIFAST: {max: 250000000}
  RTOL: {max: 50000000}
  SKNBI: {max: 1000000000}
  RTGS: {min: 100000000}
windows:
  RTGS: {open: "06:30", close: "15:00", weekdays_only: true}
  SKNBI: {open: "08:00", close: "15:00", weekdays_only: true}
rules: [intrabank_preference, bmw_enabled, rail_capability, amount_rail_limits, rail_window, breaker_open]
`

type goldenCase struct {
	Case       string `json:"case"`
	Candidates string `json:"candidates"`
	// Decisions is the SHA-256 of the result's candidates and decisions as
	// JSON: exact, without committing every decision of every case.
	Decisions string `json:"decisions_sha256"`
}

func goldenConfigs(t *testing.T) []struct{ name, yaml string } {
	t.Helper()
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	noPref := strings.Replace(sample, "intrabank_preference]", "breaker_open]", 1)
	return []struct{ name, yaml string }{
		{"shipped", read("config/money-out/routing.yaml")},
		{"e2e", read("deploy/e2e/money-out/routing.yaml")},
		{"multi_home", multiHome},
		{"no_pref", noPref},
	}
}

func goldenMatrix(t *testing.T) []goldenCase {
	t.Helper()
	amounts := []int64{1, 50_000_000, 50_000_001, 100_000_000, 250_000_001, 1_000_000_001}
	banks := []string{"014", "008", "022"}
	times := []struct {
		name string
		at   time.Time
	}{
		{"wed-0629", time.Date(2026, 11, 25, 6, 29, 0, 0, wib)},
		{"wed-1000", time.Date(2026, 11, 25, 10, 0, 0, 0, wib)},
		{"wed-1500", time.Date(2026, 11, 25, 15, 0, 0, 0, wib)},
		{"sat-1000", time.Date(2026, 11, 28, 10, 0, 0, 0, wib)},
		{"sun-2330", time.Date(2026, 11, 29, 23, 30, 0, 0, wib)},
	}
	var out []goldenCase
	for _, cfg := range goldenConfigs(t) {
		var routes []string
		for _, rail := range []string{"INTRABANK", "BIFAST", "RTOL", "SKNBI", "RTGS"} {
			for _, b := range []string{"a", "b", "c", "d", "e"} {
				routes = append(routes, "bmw-"+b+"/"+rail, "bank-middleware-"+b+"/"+rail)
			}
		}
		all := openBreakers{}
		for _, r := range routes {
			all[r] = true
		}
		breakers := []struct {
			name string
			open openBreakers
		}{
			{"none", openBreakers{}},
			{"a-bifast", openBreakers{"bmw-a/BIFAST": true, "bank-middleware-a/BIFAST": true}},
			{"b-intrabank", openBreakers{"bmw-b/INTRABANK": true, "bank-middleware-b/INTRABANK": true}},
			{"d-sknbi", openBreakers{"bmw-d/SKNBI": true, "bank-middleware-d/SKNBI": true}},
			{"ac-bifast", openBreakers{"bmw-a/BIFAST": true, "bank-middleware-a/BIFAST": true, "bmw-c/BIFAST": true, "bank-middleware-c/BIFAST": true}},
			{"all", all},
		}
		for _, br := range breakers {
			c, err := routing.ParseWith([]byte(cfg.yaml), routing.Deps{Breakers: br.open})
			if err != nil {
				t.Fatalf("%s: %v", cfg.name, err)
			}
			for _, amt := range amounts {
				for _, bank := range banks {
					for _, tm := range times {
						key := fmt.Sprintf("%s|%d|IDR|%s|%s|%s", cfg.name, amt, bank, tm.name, br.name)
						out = append(out, goldenOf(t, key, c.Route(context.Background(),
							routing.Request{TransferID: "t-" + key, Amount: amt, Currency: "IDR", BankCode: bank, Now: tm.at})))
					}
				}
			}
			key := fmt.Sprintf("%s|1000000|USD|022|wed-1000|%s", cfg.name, br.name)
			out = append(out, goldenOf(t, key, c.Route(context.Background(),
				routing.Request{TransferID: "t-" + key, Amount: 1_000_000, Currency: "USD", BankCode: "022", Now: times[1].at})))
		}
	}
	return out
}

func goldenOf(t *testing.T, key string, r routing.Result) goldenCase {
	t.Helper()
	b, err := json.Marshal(struct {
		Candidates []routing.Candidate `json:"candidates"`
		Decisions  []routing.Decision  `json:"decisions"`
	}{r.Candidates, r.Decisions})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return goldenCase{Case: key, Candidates: names(r.Candidates), Decisions: hex.EncodeToString(sum[:])}
}

// Review Focus 5: a version 1 config gives the same decisions as routing v1.
func TestV1ConfigSameDecisions(t *testing.T) {
	got := goldenMatrix(t)
	if *updateGolden {
		var buf bytes.Buffer
		buf.WriteString("[\n")
		for i, c := range got {
			b, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			buf.Write(b)
			if i < len(got)-1 {
				buf.WriteString(",")
			}
			buf.WriteString("\n")
		}
		buf.WriteString("]\n")
		if err := os.WriteFile(goldenPath, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d cases to %s", len(got), goldenPath)
		return
	}
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var want []goldenCase
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("%d cases, golden has %d", len(got), len(want))
	}
	bad := 0
	for i := range want {
		if got[i] != want[i] {
			bad++
			if bad <= 10 {
				t.Errorf("%s:\n got  %s %s\n want %s %s", want[i].Case, got[i].Candidates, got[i].Decisions, want[i].Candidates, want[i].Decisions)
			}
		}
	}
	if bad > 0 {
		t.Fatalf("%d of %d cases differ from routing v1", bad, len(want))
	}
	t.Logf("%d cases match routing v1", len(want))
}
