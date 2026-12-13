# Money-out orchestrator baseline: run cloud-o6-pass3-20261213-0525

```
run: cloud-o6-pass3-20261213-0525
commit: 18af643 (0 local changes)
host: Linux 6.18.44-fc-v1607 x86_64
docker: 4 CPUs, 16868585472 bytes, server 29.9.3
scenarios: healthy delay-a delay-c 5xx-a delay-d down-a down-c down-d timeout-a timeout-c timeout-d
rate: 5/s, duration: 10m, accounts: 20, drain: 90s
started: 2026-12-13T05:26:48Z (Sun 12:26 WIB: SKNBI/RTGS windows decide high_value)
```

## SLIs per scenario and class (GET /sla)

| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | SLI-5 cost efficiency | Avg cost | Single bank |
| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| healthy | high_value | 152 | 152 | – / – | 95 ms / 188 ms / 199 ms | 100.0 % (152/152) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| healthy | instant | 2849 | 2849 | 212 ms / 380 ms | 251 ms / 5.3 s / 5.4 s | 100.0 % (2849/2849) | 100.0 % | 0.0 % (0) | 101.3 % (2849) | 2,142 IDR | – |
| delay-a | high_value | 169 | 169 | – / – | 109 ms / 196 ms / 200 ms | 100.0 % (169/169) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-a | instant | 2832 | 2832 | 214 ms / 1.3 s | 661 ms / 5.3 s / 17.6 s | 100.0 % (2832/2832) | 100.0 % | 0.0 % (0) | 100.9 % (2832) | 2,127 IDR | – |
| delay-c | high_value | 152 | 152 | – / – | 116 ms / 197 ms / 203 ms | 100.0 % (152/152) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-c | instant | 2848 | 2848 | 221 ms / 2.2 s | 5.2 s / 7.1 s / 131.0 s | 98.4 % (2802/2848) | 100.0 % | 0.0 % (0) | 103.0 % (2848) | 2,162 IDR | – |

## Routes used per scenario and class (attempts, succeeded)

| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |
| :--- | :--- | :--- | ---: | ---: | ---: |
| healthy | instant | bank-middleware-a BIFAST | 1721 | 1721 | 60.4 % |
| healthy | instant | bank-middleware-a RTOL | 13 | 13 | 0.5 % |
| healthy | instant | bank-middleware-b INTRABANK | 429 | 429 | 15.1 % |
| healthy | instant | bank-middleware-c BIFAST | 15 | 15 | 0.5 % |
| healthy | instant | bank-middleware-d BIFAST | 671 | 671 | 23.6 % |
| delay-a | instant | bank-middleware-a BIFAST | 25 | 25 | 0.9 % |
| delay-a | instant | bank-middleware-a RTOL | 7 | 7 | 0.2 % |
| delay-a | instant | bank-middleware-b INTRABANK | 434 | 434 | 15.3 % |
| delay-a | instant | bank-middleware-c BIFAST | 1691 | 1691 | 59.7 % |
| delay-a | instant | bank-middleware-d BIFAST | 675 | 675 | 23.8 % |
| delay-c | instant | bank-middleware-a BIFAST | 133 | 133 | 4.6 % |
| delay-c | instant | bank-middleware-a RTOL | 39 | 39 | 1.3 % |
| delay-c | instant | bank-middleware-b INTRABANK | 448 | 448 | 15.5 % |
| delay-c | instant | bank-middleware-c BIFAST | 46 | 0 | 1.6 % |
| delay-c | instant | bank-middleware-d BIFAST | 2228 | 2228 | 77.0 % |

## Route health at the end of each scenario (GET /routes/health, window)

| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |
| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | bank-middleware-a BIFAST | healthy | – | CLOSED | 520 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-a RTOL | healthy | – | CLOSED | 4 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-b INTRABANK | healthy | – | CLOSED | 124 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-c BIFAST | healthy | – | CLOSED | 4 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-d BIFAST | healthy | – | CLOSED | 181 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-a RTOL | healthy | bank_recovered | OPEN | 1 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 152 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-c BIFAST | healthy | – | CLOSED | 595 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 245 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a BIFAST | healthy | no_recent_calls | CLOSED | 39 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 130 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-d BIFAST | healthy | – | CLOSED | 729 | 100.0 % | 0.0 % | 95 ms |

## Load (k6, payout requests)

| Scenario | Window (UTC) | k6 exit | Payouts |
| :--- | :--- | ---: | :--- |
| healthy | 2026-12-13T05:26:48Z to 2026-12-13T05:38:24Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-a | 2026-12-13T05:38:24Z to 2026-12-13T05:50:00Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-c | 2026-12-13T05:50:00Z to 2026-12-13T06:01:36Z | 0 | 3000 payouts, 3000 accepted (201) |
