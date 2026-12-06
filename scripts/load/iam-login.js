// IAM M3.4 load check, logins (spec/2026-12-05 Development Plan - IAM.md
// Task M3.4): POST /api/v1/auth/login at a constant RATE (default 50/s) for
// DURATION (default 2m), with the right password, across USERS users
// registered in setup (bcrypt cost 12, the compose default).
//
// Every login takes the audit chain's advisory lock (T§7.1), which is what
// this measures against a build from before IAM. Run it with
// scripts/load/iam-check.sh, which runs it on both builds and compares.
import http from 'k6/http';
import { check } from 'k6';

const AUTH = __ENV.AUTH_URL || 'http://iam-api:8080';
const USERS = parseInt(__ENV.USERS || '50');
const RATE = parseInt(__ENV.RATE || '50');
const DURATION = __ENV.DURATION || '2m';
const PASSWORD = 'load-password-123';

export const options = {
  scenarios: {
    logins: {
      executor: 'constant-arrival-rate',
      rate: RATE, timeUnit: '1s', duration: DURATION,
      preAllocatedVUs: 100, maxVUs: 600,
    },
  },
  thresholds: {
    'http_req_failed{scenario:logins}': ['rate<0.01'],
    // Not a pass bar (iam-check.sh compares builds): makes k6 export this scenario's latency alone.
    'http_req_duration{scenario:logins}': ['p(99)<60000'],
  },
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  setupTimeout: '5m',
};

const json = { 'Content-Type': 'application/json' };

export function setup() {
  const run = Date.now();
  const emails = [];
  for (let i = 0; i < USERS; i++) {
    const email = `load-login-${run}-${i}@example.com`;
    const reg = http.post(`${AUTH}/api/v1/auth/register`, JSON.stringify({ email, password: PASSWORD }),
      { headers: json, tags: { name: 'setup' } });
    if (reg.status !== 201) throw new Error(`register ${i}: ${reg.status} ${reg.body}`);
    emails.push(email);
  }
  return { emails };
}

export default function (data) {
  const email = data.emails[Math.floor(Math.random() * data.emails.length)];
  const res = http.post(`${AUTH}/api/v1/auth/login`, JSON.stringify({ email, password: PASSWORD }),
    { headers: json, tags: { name: 'login' } });
  check(res, { 'logged in (200)': (r) => r.status === 200 });
}
