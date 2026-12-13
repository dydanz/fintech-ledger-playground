# Money-out orchestrator baseline: run cloud-o6-pass2-20261213-0405

```
run: cloud-o6-pass2-20261213-0405
commit: ec85c27 (0 local changes)
host: Linux 6.18.44-fc-v1607 x86_64
docker: 4 CPUs, 16868585472 bytes, server 29.9.3
scenarios: healthy delay-a delay-c 5xx-a delay-d down-a down-c down-d
rate: 5/s, duration: 10m, accounts: 20, drain: 90s
started: 2026-12-13T04:06:46Z (Sun 11:06 WIB: SKNBI/RTGS windows decide high_value)
```

## SLIs per scenario and class (GET /sla)

| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | SLI-5 cost efficiency | Avg cost | Single bank |
| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| healthy | high_value | 139 | 139 | – / – | 107 ms / 190 ms / 204 ms | 100.0 % (139/139) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| healthy | instant | 2862 | 2862 | 212 ms / 382 ms | 255 ms / 5.3 s / 5.4 s | 100.0 % (2862/2862) | 100.0 % | 0.0 % (0) | 101.0 % (2862) | 2,118 IDR | – |
| delay-a | high_value | 164 | 164 | – / – | 116 ms / 197 ms / 204 ms | 100.0 % (164/164) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-a | instant | 2836 | 2836 | 217 ms / 1.4 s | 664 ms / 5.3 s / 17.5 s | 100.0 % (2836/2836) | 100.0 % | 0.0 % (0) | 101.1 % (2836) | 2,123 IDR | – |
| delay-c | high_value | 150 | 150 | – / – | 98 ms / 195 ms / 204 ms | 100.0 % (150/150) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-c | instant | 2850 | 2849 | 240 ms / 59.4 s | 5.2 s / 63.9 s / 166.6 s | 91.1 % (2596/2849) | 100.0 % | 0.0 % (0) | 101.0 % (2849) | 2,137 IDR | – |
| 5xx-a | high_value | 151 | 151 | – / – | 100 ms / 199 ms / 204 ms | 100.0 % (151/151) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| 5xx-a | instant | 2850 | 2850 | 218 ms / 397 ms | 5.2 s / 5.4 s / 5.4 s | 100.0 % (2850/2850) | 100.0 % | 0.0 % (0) | 100.2 % (2850) | 2,118 IDR | – |

## Routes used per scenario and class (attempts, succeeded)

| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |
| :--- | :--- | :--- | ---: | ---: | ---: |
| healthy | instant | bank-middleware-a BIFAST | 1720 | 1720 | 60.1 % |
| healthy | instant | bank-middleware-a RTOL | 10 | 10 | 0.3 % |
| healthy | instant | bank-middleware-b INTRABANK | 453 | 453 | 15.8 % |
| healthy | instant | bank-middleware-c BIFAST | 18 | 18 | 0.6 % |
| healthy | instant | bank-middleware-d BIFAST | 661 | 661 | 23.1 % |
| delay-a | instant | bank-middleware-a BIFAST | 23 | 23 | 0.8 % |
| delay-a | instant | bank-middleware-a RTOL | 10 | 10 | 0.4 % |
| delay-a | instant | bank-middleware-b INTRABANK | 444 | 444 | 15.7 % |
| delay-a | instant | bank-middleware-c BIFAST | 1694 | 1694 | 59.7 % |
| delay-a | instant | bank-middleware-d BIFAST | 665 | 665 | 23.4 % |
| delay-c | instant | bank-middleware-a BIFAST | 726 | 726 | 24.7 % |
| delay-c | instant | bank-middleware-a RTOL | 9 | 9 | 0.3 % |
| delay-c | instant | bank-middleware-b INTRABANK | 428 | 428 | 14.6 % |
| delay-c | instant | bank-middleware-c BIFAST | 89 | 0 | 3.0 % |
| delay-c | instant | bank-middleware-d BIFAST | 1686 | 1686 | 57.4 % |
| 5xx-a | instant | bank-middleware-a BIFAST | 8 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-a RTOL | 8 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-b INTRABANK | 436 | 436 | 15.2 % |
| 5xx-a | instant | bank-middleware-c BIFAST | 115 | 115 | 4.0 % |
| 5xx-a | instant | bank-middleware-d BIFAST | 2299 | 2299 | 80.2 % |

## Route health at the end of each scenario (GET /routes/health, window)

| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |
| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | bank-middleware-a BIFAST | healthy | – | CLOSED | 504 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-a RTOL | healthy | – | CLOSED | 3 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-b INTRABANK | healthy | – | CLOSED | 136 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-c BIFAST | healthy | – | CLOSED | 8 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-d BIFAST | healthy | – | CLOSED | 172 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-a RTOL | healthy | bank_recovered | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 173 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-c BIFAST | healthy | – | CLOSED | 591 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 208 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a BIFAST | healthy | breaker_closed | CLOSED | 323 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a RTOL | healthy | bank_recovered | CLOSED | 5 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 121 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 5 | – | 0.0 % | 19.5 s |
| delay-c | bank-middleware-d BIFAST | healthy | – | CLOSED | 422 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 2 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 117 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 25 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 628 | 100.0 % | 0.0 % | 95 ms |

## Load (k6, payout requests)

| Scenario | Window (UTC) | k6 exit | Payouts |
| :--- | :--- | ---: | :--- |
| healthy | 2026-12-13T04:06:46Z to 2026-12-13T04:18:22Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-a | 2026-12-13T04:18:23Z to 2026-12-13T04:29:58Z | 0 | 3000 payouts, 3000 accepted (201) |
| delay-c | 2026-12-13T04:29:59Z to 2026-12-13T04:41:35Z | 0 | 3000 payouts, 3000 accepted (201) |
| 5xx-a | 2026-12-13T04:41:35Z to 2026-12-13T04:53:11Z | 0 | 3001 payouts, 3001 accepted (201) |
