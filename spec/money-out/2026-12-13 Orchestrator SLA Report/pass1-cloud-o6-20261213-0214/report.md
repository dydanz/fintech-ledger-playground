# Money-out orchestrator baseline: run cloud-o6-20261213-0214

```
run: cloud-o6-20261213-0214
commit: bc8b60a (2 local changes)
host: Linux 6.18.44-fc-v1607 x86_64
docker: 4 CPUs, 16868585472 bytes, server 29.9.3
scenarios: healthy delay-a delay-c 5xx-a delay-d down-a down-c down-d
rate: 5/s, duration: 10m, accounts: 20, drain: 90s
started: 2026-12-13T02:14:31Z (Sun 09:14 WIB: SKNBI/RTGS windows decide high_value)
```

## SLIs per scenario and class (GET /sla)

| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | SLI-5 cost efficiency | Avg cost | Single bank |
| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| healthy | high_value | 131 | 131 | – / – | 105 ms / 197 ms / 203 ms | 100.0 % (131/131) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| healthy | instant | 2870 | 2870 | 213 ms / 389 ms | 653 ms / 5.3 s / 5.4 s | 100.0 % (2870/2870) | 100.0 % | 0.0 % (0) | 101.0 % (2870) | 2,094 IDR | – |
| delay-a | high_value | 161 | 161 | – / – | 110 ms / 199 ms / 205 ms | 100.0 % (161/161) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-a | instant | 2840 | 2840 | 215 ms / 891 ms | 659 ms / 5.3 s / 5.4 s | 100.0 % (2840/2840) | 100.0 % | 0.0 % (0) | 100.7 % (2840) | 2,145 IDR | – |
| delay-c | high_value | 160 | 160 | – / – | 105 ms / 194 ms / 207 ms | 100.0 % (160/160) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-c | instant | 2841 | 2841 | 318 ms / 239.4 s | 5.3 s / 217.7 s / 364.5 s | 76.3 % (2168/2841) | 100.0 % | 0.0 % (0) | 102.0 % (2841) | 2,146 IDR | – |
| 5xx-a | high_value | 162 | 162 | – / – | 107 ms / 199 ms / 208 ms | 100.0 % (162/162) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| 5xx-a | instant | 2839 | 2839 | 221 ms / 404 ms | 5.2 s / 5.4 s / 5.5 s | 100.0 % (2839/2839) | 100.0 % | 0.0 % (0) | 100.5 % (2839) | 2,091 IDR | – |
| delay-d | high_value | 158 | 158 | – / – | 91 ms / 197 ms / 205 ms | 100.0 % (158/158) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-d | instant | 2843 | 2843 | 252 ms / 76.9 s | 265 ms / 27.5 s / 101.3 s | 97.0 % (2758/2843) | 100.0 % | 0.0 % (0) | 158.7 % (2843) | 3,316 IDR | – |
| down-a | high_value | 139 | 139 | – / – | 101 ms / 198 ms / 207 ms | 100.0 % (139/139) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-a | instant | 2861 | 2861 | 222 ms / 406 ms | 5.2 s / 5.4 s / 5.4 s | 100.0 % (2861/2861) | 99.2 % | 0.0 % (0) | 100.3 % (2838) | 2,104 IDR | – |
| down-c | high_value | 159 | 159 | – / – | 112 ms / 196 ms / 203 ms | 100.0 % (159/159) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-c | instant | 2842 | 2842 | 218 ms / 401 ms | 5.2 s / 5.4 s / 5.4 s | 100.0 % (2842/2842) | 100.0 % | 0.0 % (0) | 125.9 % (2842) | 2,676 IDR | – |
| down-d | high_value | 157 | 157 | – / – | 115 ms / 202 ms / 211 ms | 100.0 % (157/157) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-d | instant | 2844 | 2844 | 219 ms / 399 ms | 259 ms / 706 ms / 796 ms | 100.0 % (2844/2844) | 99.9 % | 0.0 % (0) | 202.8 % (2841) | 4,658 IDR | – |

## Routes used per scenario and class (attempts, succeeded)

| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |
| :--- | :--- | :--- | ---: | ---: | ---: |
| healthy | instant | bank-middleware-a BIFAST | 11 | 11 | 0.4 % |
| healthy | instant | bank-middleware-a RTOL | 8 | 8 | 0.3 % |
| healthy | instant | bank-middleware-b INTRABANK | 479 | 479 | 16.7 % |
| healthy | instant | bank-middleware-c BIFAST | 1762 | 1762 | 61.4 % |
| healthy | instant | bank-middleware-d BIFAST | 610 | 610 | 21.3 % |
| delay-a | instant | bank-middleware-a BIFAST | 8 | 8 | 0.3 % |
| delay-a | instant | bank-middleware-a RTOL | 6 | 6 | 0.2 % |
| delay-a | instant | bank-middleware-b INTRABANK | 413 | 413 | 14.5 % |
| delay-a | instant | bank-middleware-c BIFAST | 1753 | 1753 | 61.7 % |
| delay-a | instant | bank-middleware-d BIFAST | 660 | 660 | 23.2 % |
| delay-c | instant | bank-middleware-a BIFAST | 864 | 864 | 28.2 % |
| delay-c | instant | bank-middleware-a RTOL | 7 | 7 | 0.2 % |
| delay-c | instant | bank-middleware-b INTRABANK | 414 | 414 | 13.5 % |
| delay-c | instant | bank-middleware-c BIFAST | 223 | 0 | 7.3 % |
| delay-c | instant | bank-middleware-d BIFAST | 1556 | 1556 | 50.8 % |
| 5xx-a | instant | bank-middleware-a BIFAST | 9 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-a RTOL | 9 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-b INTRABANK | 464 | 464 | 16.2 % |
| 5xx-a | instant | bank-middleware-d BIFAST | 2375 | 2375 | 83.1 % |
| delay-d | instant | bank-middleware-a BIFAST | 1274 | 1274 | 44.8 % |
| delay-d | instant | bank-middleware-a RTOL | 870 | 870 | 30.6 % |
| delay-d | instant | bank-middleware-b INTRABANK | 464 | 464 | 16.3 % |
| delay-d | instant | bank-middleware-d BIFAST | 235 | 235 | 8.3 % |
| down-a | instant | bank-middleware-a BIFAST | 11 | 0 | 0.4 % |
| down-a | instant | bank-middleware-a RTOL | 11 | 0 | 0.4 % |
| down-a | instant | bank-middleware-b INTRABANK | 450 | 450 | 15.7 % |
| down-a | instant | bank-middleware-d BIFAST | 2388 | 2388 | 83.5 % |
| down-c | instant | bank-middleware-a BIFAST | 42 | 42 | 1.5 % |
| down-c | instant | bank-middleware-a RTOL | 386 | 386 | 13.6 % |
| down-c | instant | bank-middleware-b INTRABANK | 417 | 417 | 14.7 % |
| down-c | instant | bank-middleware-d BIFAST | 1997 | 1997 | 70.3 % |
| down-d | instant | bank-middleware-a RTOL | 1823 | 1823 | 64.0 % |
| down-d | instant | bank-middleware-b INTRABANK | 464 | 464 | 16.3 % |
| down-d | instant | bank-middleware-c BIFAST | 554 | 554 | 19.5 % |
| down-d | instant | bank-middleware-d BIFAST | 7 | 0 | 0.2 % |

## Route health at the end of each scenario (GET /routes/health, window)

| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |
| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | bank-middleware-a BIFAST | healthy | breaker_closed | CLOSED | 2 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-a RTOL | healthy | bank_recovered | CLOSED | 2 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-b INTRABANK | healthy | – | CLOSED | 125 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-c BIFAST | healthy | – | CLOSED | 410 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-d BIFAST | healthy | – | CLOSED | 215 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 3 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 125 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-c BIFAST | healthy | – | CLOSED | 549 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 259 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a BIFAST | healthy | breaker_closed | CLOSED | 280 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a RTOL | healthy | bank_recovered | CLOSED | 1 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 127 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-d BIFAST | healthy | – | CLOSED | 440 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 1 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 1 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 133 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 580 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-a BIFAST | healthy | recovered | CLOSED | 52 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-a RTOL | healthy | bank_recovered | CLOSED | 613 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 148 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-d BIFAST | degraded | high_latency | CLOSED | 74 | 100.0 % | 0.0 % | 19.5 s |
| down-a | bank-middleware-a BIFAST | healthy | breaker_closed | OPEN | 2 | 0.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 121 | 100.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-d BIFAST | healthy | recovered | CLOSED | 662 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-a RTOL | healthy | bank_recovered | CLOSED | 83 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 106 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-d BIFAST | healthy | recovered | CLOSED | 506 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-a RTOL | healthy | bank_recovered | CLOSED | 510 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 144 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 263 | 100.0 % | 0.0 % | 95 ms |

## Load (k6, payout requests)

| Scenario | Window (UTC) | k6 exit | Payouts |
| :--- | :--- | ---: | :--- |
| healthy | 2026-12-13T02:14:31Z to 2026-12-13T02:26:08Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-a | 2026-12-13T02:26:12Z to 2026-12-13T02:37:48Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-c | 2026-12-13T02:37:48Z to 2026-12-13T02:49:24Z | 0 | 3001 payouts, 3001 accepted (201) |
| 5xx-a | 2026-12-13T02:49:24Z to 2026-12-13T03:01:00Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-d | 2026-12-13T03:01:00Z to 2026-12-13T03:12:36Z | 0 | 3001 payouts, 3001 accepted (201) |
| down-a | 2026-12-13T03:12:37Z to 2026-12-13T03:24:19Z | 0 | 3000 payouts, 3000 accepted (201) |
| down-c | 2026-12-13T03:24:20Z to 2026-12-13T03:36:02Z | 0 | 3001 payouts, 3001 accepted (201) |
| down-d | 2026-12-13T03:36:04Z to 2026-12-13T03:47:49Z | 0 | 3001 payouts, 3001 accepted (201) |
