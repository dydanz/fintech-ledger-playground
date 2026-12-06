// IAM M3.4 load check, the guarded ledger read (spec/2026-12-05 Development
// Plan - IAM.md, Task M3.4). Run by scripts/load/iam-check.sh (`make load-iam`),
// against the pre-IAM code (api.Auth: a session lookup) and HEAD (the guard:
// one Lua round trip for the session, idle key and access code) in turn.
//
// GET /api/v1/ledger/account at RATE/s (default 300, the November baseline's
// steady mixed rate) for DURATION (2m), spread over USERS users, each
// registered, given an account and logged in during setup.
//
// Requests carry a User-Agent per phase (iam-load/setup, iam-load/warmup,
// iam-load/measure), so iam-check.sh can take the server-side latency of the
// measured reads alone from ledger-api's access log.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';

const AUTH = __ENV.AUTH_URL || 'http://iam-api:8080';
const LEDGER = __ENV.LEDGER_URL || 'http://ledger-api:8081';
const ONBOARDING = __ENV.ONBOARDING_TOKEN || 'dev-onboarding-token';
const RATE = parseInt(__ENV.RATE || '300');
const DURATION = __ENV.DURATION || '2m';
const USERS = parseInt(__ENV.USERS || '50');
const PHASE = __ENV.PHASE || 'measure';
const RUN = __ENV.RUN || `${Date.now()}`;
const PASSWORD = 'load-password-123';

const ua = (phase) => ({ 'Content-Type': 'application/json', 'User-Agent': `iam-load/${phase}` });

export const options = {
  scenarios: {
    reads: {
      executor: 'constant-arrival-rate',
      rate: RATE, timeUnit: '1s', duration: DURATION,
      preAllocatedVUs: Math.max(50, RATE / 2), maxVUs: RATE * 2,
    },
  },
  // Only a sanity bar: the pass bar is relative to the pre-IAM run (iam-check.sh).
  thresholds: {
    'http_req_failed{name:account}': ['rate<0.01'],
    'http_req_duration{name:account}': ['max>=0'],
  },
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  setupTimeout: '10m',
};

export function setup() {
  const tokens = [];
  for (let i = 0; i < USERS; i += 10) {
    const n = Math.min(i + 10, USERS) - i;
    const emails = Array.from({ length: n }, (_, k) => `iam-load-${RUN}-read-${PHASE}-${i + k}@example.com`);
    const reg = http.batch(emails.map((e) => ['POST', `${AUTH}/api/v1/auth/register`,
      JSON.stringify({ email: e, password: PASSWORD }), { headers: ua('setup'), tags: { name: 'register' } }]));
    const ids = reg.map((r, k) => {
      if (r.status !== 201) throw new Error(`register ${i + k}: ${r.status} ${r.body}`);
      return r.json('id');
    });
    http.batch(ids.map((id, k) => ['POST', `${LEDGER}/internal/v1/accounts`, JSON.stringify({ user_id: id }), {
      headers: Object.assign(ua('setup'), { Authorization: `Bearer ${ONBOARDING}`, 'Idempotency-Key': `iam-load-open-${RUN}-${PHASE}-${i + k}` }),
      tags: { name: 'open' },
    }])).forEach((r, k) => {
      if (r.status !== 201) throw new Error(`open account ${i + k}: ${r.status} ${r.body}`);
    });
    http.batch(emails.map((e) => ['POST', `${AUTH}/api/v1/auth/login`,
      JSON.stringify({ email: e, password: PASSWORD }), { headers: ua('setup'), tags: { name: 'login' } }])).forEach((r, k) => {
      if (r.status !== 200) throw new Error(`login ${i + k}: ${r.status} ${r.body}`);
      tokens.push(r.json('access_token'));
    });
  }
  // One read per user before the clock starts: each token works.
  tokens.forEach((t, i) => {
    const r = http.get(`${LEDGER}/api/v1/ledger/account`,
      { headers: Object.assign(ua('setup'), { Authorization: `Bearer ${t}` }), tags: { name: 'account_check' } });
    if (r.status !== 200) throw new Error(`first read ${i}: ${r.status} ${r.body}`);
  });
  return { tokens };
}

export default function (data) {
  const t = data.tokens[exec.scenario.iterationInTest % data.tokens.length];
  const res = http.get(`${LEDGER}/api/v1/ledger/account`,
    { headers: Object.assign(ua(PHASE), { Authorization: `Bearer ${t}` }), tags: { name: 'account' } });
  check(res, { 'account 200': (r) => r.status === 200 });
}
