# Money-out orchestrator baseline: run cloud-o6-pass4-20261213-0616

```
run: cloud-o6-pass4-20261213-0616
commit: 929ba3f (0 local changes)
host: Linux 6.18.44-fc-v1607 x86_64
docker: 4 CPUs, 16868585472 bytes, server 29.9.3
scenarios: healthy delay-a delay-c 5xx-a delay-d down-a down-c down-d timeout-a timeout-c timeout-d
rate: 5/s, duration: 10m, accounts: 20, drain: 90s
started: 2026-12-13T06:17:37Z (Sun 13:17 WIB: SKNBI/RTGS windows decide high_value)
```

## SLIs per scenario and class (GET /sla)

| Scenario | Class | Transfers | Terminal | Decision p50 / p99 | Final p50 / p95 / p99 | SLI-2 met | SLI-3 success | SLI-4 ambiguity | SLI-5 cost efficiency | Avg cost | Single bank |
| :--- | :--- | ---: | ---: | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |
| healthy | high_value | 141 | 141 | – / – | 107 ms / 194 ms / 199 ms | 100.0 % (141/141) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| healthy | instant | 2860 | 2860 | 212 ms / 384 ms | 251 ms / 5.3 s / 5.4 s | 100.0 % (2860/2860) | 100.0 % | 0.0 % (0) | 101.4 % (2860) | 2,126 IDR | – |
| delay-a | high_value | 129 | 129 | – / – | 102 ms / 195 ms / 204 ms | 100.0 % (129/129) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-a | instant | 2872 | 2872 | 215 ms / 964 ms | 662 ms / 5.3 s / 17.7 s | 100.0 % (2872/2872) | 100.0 % | 0.0 % (0) | 101.2 % (2872) | 2,107 IDR | – |
| delay-c | high_value | 131 | 131 | – / – | 90 ms / 198 ms / 205 ms | 100.0 % (131/131) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-c | instant | 2870 | 2870 | 222 ms / 1.0 s | 5.2 s / 5.6 s / 127.6 s | 98.5 % (2827/2870) | 100.0 % | 0.0 % (0) | 102.1 % (2870) | 2,160 IDR | – |
| 5xx-a | high_value | 165 | 165 | – / – | 106 ms / 193 ms / 205 ms | 100.0 % (165/165) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| 5xx-a | instant | 2836 | 2836 | 212 ms / 391 ms | 5.1 s / 5.3 s / 5.4 s | 100.0 % (2836/2836) | 100.0 % | 0.0 % (0) | 100.2 % (2836) | 2,117 IDR | – |
| delay-d | high_value | 143 | 143 | – / – | 103 ms / 196 ms / 202 ms | 100.0 % (143/143) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| delay-d | instant | 2857 | 2857 | 221 ms / 1.1 s | 594 ms / 832 ms / 20.3 s | 100.0 % (2857/2857) | 100.0 % | 0.0 % (0) | 100.7 % (2857) | 2,122 IDR | – |
| down-a | high_value | 171 | 171 | – / – | 113 ms / 200 ms / 205 ms | 100.0 % (171/171) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-a | instant | 2830 | 2830 | 216 ms / 395 ms | 647 ms / 5.3 s / 5.4 s | 100.0 % (2830/2830) | 100.0 % | 0.0 % (0) | 100.3 % (2830) | 2,112 IDR | – |
| down-c | high_value | 139 | 139 | – / – | 104 ms / 196 ms / 204 ms | 100.0 % (139/139) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-c | instant | 2862 | 2862 | 218 ms / 391 ms | 5.1 s / 5.4 s / 5.4 s | 100.0 % (2862/2862) | 100.0 % | 0.0 % (0) | 152.8 % (2862) | 3,231 IDR | – |
| down-d | high_value | 129 | 129 | – / – | 112 ms / 195 ms / 204 ms | 100.0 % (129/129) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| down-d | instant | 2872 | 2872 | 217 ms / 397 ms | 245 ms / 696 ms / 808 ms | 100.0 % (2872/2872) | 100.0 % | 0.0 % (0) | 136.5 % (2872) | 4,877 IDR | – |
| timeout-a | high_value | 154 | 154 | – / – | 118 ms / 197 ms / 206 ms | 100.0 % (154/154) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| timeout-a | instant | 2847 | 2847 | 219 ms / 711 ms | 660 ms / 5.3 s / 5.4 s | 100.0 % (2847/2847) | 100.0 % | 0.0 % (0) | 101.8 % (2847) | 2,140 IDR | – |
| timeout-c | high_value | 140 | 140 | – / – | 100 ms / 192 ms / 205 ms | 100.0 % (140/140) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| timeout-c | instant | 2860 | 2860 | 217 ms / 697 ms | 5.2 s / 5.4 s / 5.7 s | 99.5 % (2846/2860) | 100.0 % | 0.0 % (0) | 133.2 % (2860) | 2,738 IDR | – |
| timeout-d | high_value | 137 | 137 | – / – | 97 ms / 187 ms / 197 ms | 100.0 % (137/137) | 0.0 % | 0.0 % (0) | – (0) | – | – |
| timeout-d | instant | 2864 | 2864 | 220 ms / 805 ms | 262 ms / 740 ms / 1.4 s | 100.0 % (2864/2864) | 100.0 % | 0.0 % (0) | 128.8 % (2864) | 4,600 IDR | – |

## Routes used per scenario and class (attempts, succeeded)

| Scenario | Class | Route | Attempts | Succeeded | Share of the class's attempts |
| :--- | :--- | :--- | ---: | ---: | ---: |
| healthy | instant | bank-middleware-a BIFAST | 1727 | 1727 | 60.4 % |
| healthy | instant | bank-middleware-a RTOL | 15 | 15 | 0.5 % |
| healthy | instant | bank-middleware-b INTRABANK | 452 | 452 | 15.8 % |
| healthy | instant | bank-middleware-c BIFAST | 13 | 13 | 0.5 % |
| healthy | instant | bank-middleware-d BIFAST | 653 | 653 | 22.8 % |
| delay-a | instant | bank-middleware-a BIFAST | 24 | 24 | 0.8 % |
| delay-a | instant | bank-middleware-a RTOL | 10 | 10 | 0.3 % |
| delay-a | instant | bank-middleware-b INTRABANK | 468 | 468 | 16.3 % |
| delay-a | instant | bank-middleware-c BIFAST | 1666 | 1666 | 58.0 % |
| delay-a | instant | bank-middleware-d BIFAST | 704 | 704 | 24.5 % |
| delay-c | instant | bank-middleware-a BIFAST | 173 | 173 | 5.9 % |
| delay-c | instant | bank-middleware-a RTOL | 25 | 25 | 0.9 % |
| delay-c | instant | bank-middleware-b INTRABANK | 430 | 430 | 14.8 % |
| delay-c | instant | bank-middleware-c BIFAST | 43 | 0 | 1.5 % |
| delay-c | instant | bank-middleware-d BIFAST | 2242 | 2242 | 77.0 % |
| 5xx-a | instant | bank-middleware-a BIFAST | 8 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-a RTOL | 9 | 0 | 0.3 % |
| 5xx-a | instant | bank-middleware-b INTRABANK | 435 | 435 | 15.2 % |
| 5xx-a | instant | bank-middleware-c BIFAST | 956 | 956 | 33.5 % |
| 5xx-a | instant | bank-middleware-d BIFAST | 1445 | 1445 | 50.6 % |
| delay-d | instant | bank-middleware-a BIFAST | 501 | 501 | 17.5 % |
| delay-d | instant | bank-middleware-a RTOL | 6 | 6 | 0.2 % |
| delay-d | instant | bank-middleware-b INTRABANK | 442 | 442 | 15.5 % |
| delay-d | instant | bank-middleware-c BIFAST | 1870 | 1870 | 65.5 % |
| delay-d | instant | bank-middleware-d BIFAST | 38 | 38 | 1.3 % |
| down-a | instant | bank-middleware-a BIFAST | 9 | 0 | 0.3 % |
| down-a | instant | bank-middleware-a RTOL | 7 | 0 | 0.2 % |
| down-a | instant | bank-middleware-b INTRABANK | 439 | 439 | 15.4 % |
| down-a | instant | bank-middleware-c BIFAST | 2001 | 2001 | 70.3 % |
| down-a | instant | bank-middleware-d BIFAST | 390 | 390 | 13.7 % |
| down-c | instant | bank-middleware-a BIFAST | 113 | 113 | 3.9 % |
| down-c | instant | bank-middleware-a RTOL | 796 | 796 | 27.7 % |
| down-c | instant | bank-middleware-b INTRABANK | 437 | 437 | 15.2 % |
| down-c | instant | bank-middleware-c BIFAST | 10 | 0 | 0.3 % |
| down-c | instant | bank-middleware-d BIFAST | 1516 | 1516 | 52.8 % |
| down-d | instant | bank-middleware-a BIFAST | 1 | 1 | 0.0 % |
| down-d | instant | bank-middleware-a RTOL | 1989 | 1989 | 69.0 % |
| down-d | instant | bank-middleware-b INTRABANK | 452 | 452 | 15.7 % |
| down-d | instant | bank-middleware-c BIFAST | 430 | 430 | 14.9 % |
| down-d | instant | bank-middleware-d BIFAST | 10 | 0 | 0.3 % |
| timeout-a | instant | bank-middleware-a RTOL | 23 | 23 | 0.8 % |
| timeout-a | instant | bank-middleware-b INTRABANK | 447 | 447 | 15.7 % |
| timeout-a | instant | bank-middleware-c BIFAST | 1827 | 1827 | 64.2 % |
| timeout-a | instant | bank-middleware-d BIFAST | 550 | 550 | 19.3 % |
| timeout-c | instant | bank-middleware-a RTOL | 478 | 478 | 16.6 % |
| timeout-c | instant | bank-middleware-b INTRABANK | 493 | 493 | 17.2 % |
| timeout-c | instant | bank-middleware-c BIFAST | 14 | 0 | 0.5 % |
| timeout-c | instant | bank-middleware-d BIFAST | 1889 | 1889 | 65.7 % |
| timeout-d | instant | bank-middleware-a RTOL | 1772 | 1772 | 61.9 % |
| timeout-d | instant | bank-middleware-b INTRABANK | 430 | 430 | 15.0 % |
| timeout-d | instant | bank-middleware-c BIFAST | 639 | 639 | 22.3 % |
| timeout-d | instant | bank-middleware-d BIFAST | 23 | 23 | 0.8 % |

## Route health at the end of each scenario (GET /routes/health, window)

| Scenario | Route | State | Reason | Breaker | Calls | Success | Unknown | First answer p95 |
| :--- | :--- | :--- | :--- | :--- | ---: | ---: | ---: | :--- |
| healthy | bank-middleware-a BIFAST | healthy | – | CLOSED | 468 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-a RTOL | healthy | – | CLOSED | 5 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-b INTRABANK | healthy | – | CLOSED | 132 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-c BIFAST | healthy | – | CLOSED | 3 | 100.0 % | 0.0 % | 95 ms |
| healthy | bank-middleware-d BIFAST | healthy | – | CLOSED | 171 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-a BIFAST | healthy | bank_recovered | OPEN | 2 | 100.0 % | 150.0 % | 19.5 s |
| delay-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| delay-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 161 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-c BIFAST | healthy | – | CLOSED | 530 | 100.0 % | 0.0 % | 95 ms |
| delay-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 262 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-a BIFAST | healthy | no_recent_calls | CLOSED | 54 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 123 | 100.0 % | 0.0 % | 95 ms |
| delay-c | bank-middleware-d BIFAST | healthy | – | CLOSED | 674 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-a BIFAST | healthy | bank_recovered | OPEN | 1 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 1 | – | 100.0 % | 95 ms |
| 5xx-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 90 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 383 | 100.0 % | 0.0 % | 95 ms |
| 5xx-a | bank-middleware-d BIFAST | healthy | – | CLOSED | 240 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-a BIFAST | healthy | bank_recovered | CLOSED | 252 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-a RTOL | healthy | breaker_closed | CLOSED | 2 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 128 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 507 | 100.0 % | 0.0 % | 95 ms |
| delay-d | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 4 | 100.0 % | 0.0 % | 19.5 s |
| down-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 1 | 0.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 117 | 100.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-c BIFAST | healthy | no_recent_calls | CLOSED | 501 | 100.0 % | 0.0 % | 95 ms |
| down-a | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 145 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-a RTOL | healthy | breaker_closed | CLOSED | 142 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 94 | 100.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-c BIFAST | healthy | breaker_closed | OPEN | 2 | 0.0 % | 0.0 % | 95 ms |
| down-c | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 466 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-a RTOL | healthy | breaker_closed | CLOSED | 611 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 143 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 154 | 100.0 % | 0.0 % | 95 ms |
| down-d | bank-middleware-d BIFAST | healthy | breaker_closed | OPEN | 3 | 0.0 % | 0.0 % | 95 ms |
| timeout-a | bank-middleware-a RTOL | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 19.5 s |
| timeout-a | bank-middleware-b INTRABANK | healthy | – | CLOSED | 137 | 100.0 % | 0.0 % | 95 ms |
| timeout-a | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 465 | 100.0 % | 0.0 % | 95 ms |
| timeout-a | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 204 | 100.0 % | 0.0 % | 95 ms |
| timeout-c | bank-middleware-a RTOL | healthy | no_recent_calls | CLOSED | 305 | 100.0 % | 0.0 % | 95 ms |
| timeout-c | bank-middleware-b INTRABANK | healthy | – | CLOSED | 179 | 100.0 % | 0.0 % | 95 ms |
| timeout-c | bank-middleware-c BIFAST | healthy | breaker_closed | OPEN | 2 | – | 100.0 % | 29.5 s |
| timeout-c | bank-middleware-d BIFAST | healthy | no_recent_calls | CLOSED | 504 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-a RTOL | healthy | no_recent_calls | CLOSED | 460 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-b INTRABANK | healthy | – | CLOSED | 136 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-c BIFAST | healthy | recovered | CLOSED | 281 | 100.0 % | 0.0 % | 95 ms |
| timeout-d | bank-middleware-d BIFAST | healthy | breaker_closed | OPEN | 2 | 100.0 % | 100.0 % | 29.5 s |

## Load (k6, payout requests)

| Scenario | Window (UTC) | k6 exit | Payouts |
| :--- | :--- | ---: | :--- |
| healthy | 2026-12-13T06:17:37Z to 2026-12-13T06:29:13Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-a | 2026-12-13T06:29:13Z to 2026-12-13T06:40:49Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-c | 2026-12-13T06:40:49Z to 2026-12-13T06:52:25Z | 0 | 3001 payouts, 3001 accepted (201) |
| 5xx-a | 2026-12-13T06:52:25Z to 2026-12-13T07:04:01Z | 0 | 3001 payouts, 3001 accepted (201) |
| delay-d | 2026-12-13T07:04:01Z to 2026-12-13T07:15:37Z | 0 | 3000 payouts, 3000 accepted (201) |
| down-a | 2026-12-13T07:15:37Z to 2026-12-13T07:27:19Z | 0 | 3001 payouts, 3001 accepted (201) |
| down-c | 2026-12-13T07:27:20Z to 2026-12-13T07:39:02Z | 0 | 3001 payouts, 3001 accepted (201) |
| down-d | 2026-12-13T07:39:03Z to 2026-12-13T07:50:44Z | 0 | 3001 payouts, 3001 accepted (201) |
| timeout-a | 2026-12-13T07:50:44Z to 2026-12-13T08:02:21Z | 0 | 3001 payouts, 3001 accepted (201) |
| timeout-c | 2026-12-13T08:02:21Z to 2026-12-13T08:13:57Z | 0 | 3000 payouts, 3000 accepted (201) |
| timeout-d | 2026-12-13T08:13:57Z to 2026-12-13T08:25:33Z | 0 | 3001 payouts, 3001 accepted (201) |
