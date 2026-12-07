// IAM M3.4 load check, logins (spec/2026-12-05 Development Plan - IAM.md,
// Task M3.4). Run by scripts/load/iam-check.sh (`make load-iam`), against the
// pre-IAM code and HEAD in turn, with the same settings.
//
// Logins at RATE/s (default 50) for DURATION (2m), spread over USERS users
// registered in setup (bcrypt cost from the stack: BCRYPT_COST=12). Every
// login writes the audit row under the chain lock on HEAD (TRD §7.1), which is
// what this measures.
//
// Requests carry a User-Agent per phase (iam-load/setup, iam-load/warmup,
// iam-load/measure), so iam-check.sh can take the server-side latency of the
// measured logins alone from the access log.
import http from 'k6/http';
import { check } from 'k6';
import exec from 'k6/execution';

const AUTH = __ENV.AUTH_URL || 'http://iam-api:8080';
const RATE = parseInt(__ENV.RATE || '50');
const DURATION = __ENV.DURATION || '2m';
const USERS = parseInt(__ENV.USERS || '100');
const PHASE = __ENV.PHASE || 'measure';
const RUN = __ENV.RUN || `${Date.now()}`;
const PASSWORD = 'load-password-123';

const ua = (phase) => ({ 'Content-Type': 'application/json', 'User-Agent': `iam-load/${phase}` });

export const options = {
  scenarios: {
    logins: {
      executor: 'constant-arrival-rate',
      rate: RATE, timeUnit: '1s', duration: DURATION,
      // A bcrypt-12 login holds a VU for its whole latency: enough VUs that a
      // slower server shows up as latency, and dropped_iterations past maxVUs.
      preAllocatedVUs: Math.max(20, RATE * 2), maxVUs: RATE * 10,
    },
  },
  // Only a sanity bar: the pass bar is relative to the pre-IAM run (iam-check.sh).
  thresholds: {
    'http_req_failed{name:login}': ['rate<0.01'],
    'http_req_duration{name:login}': ['max>=0'],
  },
  summaryTrendStats: ['avg', 'min', 'med', 'p(90)', 'p(95)', 'p(99)', 'max'],
  setupTimeout: '10m',
};

const email = (i) => `iam-load-${RUN}-${PHASE}-${i}@example.com`;

export function setup() {
  // Registered 10 at a time: each is one bcrypt hash on the server.
  for (let i = 0; i < USERS; i += 10) {
    const batch = [];
    for (let j = i; j < Math.min(i + 10, USERS); j++) {
      batch.push(['POST', `${AUTH}/api/v1/auth/register`,
        JSON.stringify({ email: email(j), password: PASSWORD }), { headers: ua('setup'), tags: { name: 'register' } }]);
    }
    http.batch(batch).forEach((r, k) => {
      if (r.status !== 201) throw new Error(`register ${i + k}: ${r.status} ${r.body}`);
    });
  }
  // One login at a time, to show what a single bcrypt-12 login costs on this
  // machine: RATE x that is the CPU the measured phase needs.
  const lat = [];
  for (let i = 0; i < 10; i++) {
    const r = http.post(`${AUTH}/api/v1/auth/login`, JSON.stringify({ email: email(i), password: PASSWORD }),
      { headers: ua('setup'), tags: { name: 'login_calibrate' } });
    if (r.status !== 200) throw new Error(`calibration login ${i}: ${r.status} ${r.body}`);
    lat.push(r.timings.duration);
  }
  lat.sort((a, b) => a - b);
  const med = (lat[4] + lat[5]) / 2;
  console.log(`calibration: one login alone takes ${med.toFixed(1)} ms (median of 10); ` +
    `${RATE}/s needs about ${(RATE * med / 1000).toFixed(1)} CPU cores of bcrypt`);
  return {};
}

export default function () {
  const i = exec.scenario.iterationInTest % USERS;
  const res = http.post(`${AUTH}/api/v1/auth/login`, JSON.stringify({ email: email(i), password: PASSWORD }),
    { headers: ua(PHASE), tags: { name: 'login' } });
  check(res, {
    'login 200': (r) => r.status === 200,
    'has access_token': (r) => r.status === 200 && !!r.json('access_token'),
  });
}
