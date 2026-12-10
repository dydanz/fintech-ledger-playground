// Money-out load through the core's payout-adapter (orchestrator O1.5,
// spec/money-out/2026-12-10 Development Plan - MOM Orchestrator.md): payouts
// at a constant RATE for DURATION, from ACCOUNTS funded accounts, with a mix
// of amounts and beneficiary banks that reaches every rail MOM routes today:
//
//   70 %  10,000 to 1,000,000 IDR, another bank        instant, BIFAST
//   15 %  10,000 to 1,000,000 IDR, bank 014            instant, INTRABANK (bank B)
//   10 %  50,000,000 to 250,000,000 IDR, another bank  instant, BIFAST (above RTOL's max)
//    5 %  300,000,000 to 900,000,000 IDR               high_value, SKNBI or RTGS (bank D;
//                                                      outside their windows: FAILED CUTOFF)
//
// The class is derived by MOM from routing.yaml's bands (nothing is asked).
// Run it with `make load-money-out` (scripts/load/money-out-baseline.sh),
// which also applies the faults and collects GET /sla.
import http from 'k6/http';
import { check } from 'k6';

const AUTH = __ENV.AUTH_URL || 'http://iam-api:8080';
const LEDGER = __ENV.LEDGER_URL || 'http://ledger-api:8081';
const PAYOUT = __ENV.PAYOUT_URL || 'http://payout-adapter:8087';
const ONBOARDING = __ENV.ONBOARDING_TOKEN || 'dev-onboarding-token';
const PAYMENTS = __ENV.PAYMENTS_TOKEN || 'dev-payments-token';
const ACCOUNTS = parseInt(__ENV.ACCOUNTS || '20');
const RATE = parseInt(__ENV.RATE || '5');
const DURATION = __ENV.DURATION || '10m';
// Each account's top-up: 900 B IDR covers 10 min at 5/s of the mix above.
const FUND = parseInt(__ENV.FUND || '900000000000');
const RUN = __ENV.RUN || `${Date.now()}`;
const OTHER_BANKS = ['002', '008', '009', '011', '013', '022', '200', '451'];

export const options = {
  scenarios: {
    payouts: {
      executor: 'constant-arrival-rate',
      rate: RATE, timeUnit: '1s', duration: DURATION,
      preAllocatedVUs: 20, maxVUs: 100,
    },
  },
  thresholds: {
    // The request is accepted (201) once the debit settled and the command is
    // in the outbox; the transfer's outcome comes later and is MOM's SLI.
    'http_req_failed{scenario:payouts}': ['rate<0.01'],
    'checks{scenario:payouts}': ['rate>0.99'],
  },
  setupTimeout: '5m',
};

const json = { 'Content-Type': 'application/json' };

export function setup() {
  const accounts = [];
  for (let i = 0; i < ACCOUNTS; i++) {
    const reg = http.post(`${AUTH}/api/v1/auth/register`,
      JSON.stringify({ email: `mo-load-${RUN}-${i}@example.com`, password: 'load-password-123' }), { headers: json });
    if (reg.status !== 201) throw new Error(`register ${i}: ${reg.status} ${reg.body}`);
    const open = http.post(`${LEDGER}/internal/v1/accounts`, JSON.stringify({ user_id: reg.json('id') }), {
      headers: Object.assign({ Authorization: `Bearer ${ONBOARDING}`, 'Idempotency-Key': `mo-load-open-${RUN}-${i}` }, json),
    });
    if (open.status !== 201) throw new Error(`open ${i}: ${open.status} ${open.body}`);
    const acct = open.json('account.id');
    const fund = http.post(`${LEDGER}/internal/v1/accounts/${acct}/credits`, JSON.stringify({ amount: FUND, currency: 'IDR' }), {
      headers: Object.assign({ Authorization: `Bearer ${PAYMENTS}`, 'Idempotency-Key': `mo-load-fund-${RUN}-${i}` }, json),
    });
    if (fund.status !== 201) throw new Error(`fund ${i}: ${fund.status} ${fund.body}`);
    accounts.push(acct);
  }
  return { accounts };
}

function between(lo, hi) {
  return lo + Math.floor(Math.random() * (hi - lo + 1));
}

function pick(xs) {
  return xs[Math.floor(Math.random() * xs.length)];
}

// shape returns the amount, the beneficiary bank and a tag for the mix.
function shape() {
  const r = Math.random();
  if (r < 0.70) return [between(10000, 1000000), pick(OTHER_BANKS), 'small'];
  if (r < 0.85) return [between(10000, 1000000), '014', 'intrabank'];
  if (r < 0.95) return [between(50000000, 250000000), pick(OTHER_BANKS), 'mid'];
  return [between(300000000, 900000000), pick(OTHER_BANKS), 'high_value'];
}

function uuid4() {
  const h = '0123456789abcdef';
  let s = '';
  for (let i = 0; i < 36; i++) {
    if (i === 8 || i === 13 || i === 18 || i === 23) s += '-';
    else if (i === 14) s += '4';
    else if (i === 19) s += h[8 + Math.floor(Math.random() * 4)];
    else s += h[Math.floor(Math.random() * 16)];
  }
  return s;
}

export default function (data) {
  const [amount, bank, mix] = shape();
  const accountNo = `${between(1000000000, 9999999999)}`;
  const res = http.post(`${PAYOUT}/internal/v1/payouts`, JSON.stringify({
    transfer_id: uuid4(), account_id: pick(data.accounts), amount, currency: 'IDR',
    beneficiary: { bank_code: bank, account_no: accountNo },
  }), {
    headers: Object.assign({ Authorization: `Bearer ${PAYMENTS}` }, json),
    tags: { name: 'payout', mix },
  });
  check(res, { 'payout accepted (201)': (r) => r.status === 201 });
}
