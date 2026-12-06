// IAM M3.4 load check, the guarded ledger read (spec/2026-12-05 Development
// Plan - IAM.md Task M3.4): GET /api/v1/ledger/account at a constant RATE
// (default 300/s, the November mixed-load rate) for DURATION (default 2m),
// across USERS users who each have an account and a session.
//
// On main every request goes through the guard (one Lua call: session, idle
// key, access code); before IAM it went through api.Auth (a session GET).
// Run it with scripts/load/iam-check.sh, which runs it on both builds and
// compares p99.
import http from 'k6/http';
import { check } from 'k6';

const AUTH = __ENV.AUTH_URL || 'http://iam-api:8080';
const LEDGER = __ENV.LEDGER_URL || 'http://ledger-api:8081';
const ONBOARDING = __ENV.ONBOARDING_TOKEN || 'dev-onboarding-token';
const USERS = parseInt(__ENV.USERS || '50');
const RATE = parseInt(__ENV.RATE || '300');
const DURATION = __ENV.DURATION || '2m';
const PASSWORD = 'load-password-123';

export const options = {
  scenarios: {
    reads: {
      executor: 'constant-arrival-rate',
      rate: RATE, timeUnit: '1s', duration: DURATION,
      preAllocatedVUs: 100, maxVUs: 400,
    },
  },
  thresholds: {
    'http_req_failed{scenario:reads}': ['rate<0.01'],
    // Not a pass bar (iam-check.sh compares builds): makes k6 export this scenario's latency alone.
    'http_req_duration{scenario:reads}': ['p(99)<60000'],
  },
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  setupTimeout: '5m',
};

const json = { 'Content-Type': 'application/json' };

export function setup() {
  const run = Date.now();
  const tokens = [];
  for (let i = 0; i < USERS; i++) {
    const email = `load-read-${run}-${i}@example.com`;
    const reg = http.post(`${AUTH}/api/v1/auth/register`, JSON.stringify({ email, password: PASSWORD }),
      { headers: json, tags: { name: 'setup' } });
    if (reg.status !== 201) throw new Error(`register ${i}: ${reg.status} ${reg.body}`);
    const open = http.post(`${LEDGER}/internal/v1/accounts`, JSON.stringify({ user_id: reg.json('id') }), {
      headers: Object.assign({ Authorization: `Bearer ${ONBOARDING}`, 'Idempotency-Key': `load-read-open-${run}-${i}` }, json),
      tags: { name: 'setup' },
    });
    if (open.status !== 201) throw new Error(`open ${i}: ${open.status} ${open.body}`);
    const login = http.post(`${AUTH}/api/v1/auth/login`, JSON.stringify({ email, password: PASSWORD }),
      { headers: json, tags: { name: 'setup' } });
    if (login.status !== 200) throw new Error(`login ${i}: ${login.status} ${login.body}`);
    tokens.push(login.json('access_token'));
  }
  return { tokens };
}

export default function (data) {
  const token = data.tokens[Math.floor(Math.random() * data.tokens.length)];
  const res = http.get(`${LEDGER}/api/v1/ledger/account`,
    { headers: { Authorization: `Bearer ${token}` }, tags: { name: 'account' } });
  check(res, { 'account read (200)': (r) => r.status === 200 });
}
