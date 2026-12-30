import assert from 'node:assert/strict';
import { mkdtemp, mkdir, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

// Offline stub of the private viem install the script imports from the wallet
// directory. Nothing here touches a network, a signer or a real key: the account
// and client are process-wide hooks the tests below replace.
const walletDir = await mkdtemp(join(tmpdir(), 'nuri-pay-test-wallet-'));
const viemStub = `
export function getAddress(address) {
  if (!/^0x[0-9a-fA-F]{40}$/.test(address)) throw new Error('invalid address');
  return address;
}
export const toHex = (bytes) => '0x' + Buffer.from(bytes).toString('hex');
export const parseAbi = (abi) => abi;
export const privateKeyToAccount = (key) => globalThis.__nuriStub.account(key);
export const createPublicClient = () => ({ readContract: (...args) => globalThis.__nuriStub.readContract(...args) });
export const http = () => ({});
`;
await mkdir(join(walletDir, 'node_modules/viem/_esm/accounts'), { recursive: true });
await writeFile(join(walletDir, 'node_modules/viem/_esm/accounts/index.js'), viemStub);
await writeFile(join(walletDir, 'node_modules/viem/_esm/index.js'), viemStub);
process.env.NURI_TEST_WALLET_DIR = walletDir;
globalThis.__nuriStub = {
  account: () => { throw new Error('stub: no signer'); },
  readContract: () => { throw new Error('stub: no client'); },
};

const { DEFAULT_CEILINGS, MAX_AMOUNT_UNITS, MAX_TIMEOUT_SECONDS, resolveCeilings, selectExactBaseRequirement, signExactPayment, requestIdFrom, run } =
  await import('./nuri-pay-test.mjs');

const baseRequirement = {
  scheme: 'exact',
  network: 'eip155:8453',
  amount: '1000',
  asset: '0x833589fcd6edb6e08f4c7c32d4f71b54bda02913',
  payTo: '0xd353663587c3eFbeF566cbA5527D755D624E0205',
  maxTimeoutSeconds: 60,
  extra: { name: 'USD Coin', version: '2' },
};
const challenge = (overrides = {}) => ({ accepts: [{ ...baseRequirement, ...overrides }] });

test('signs the exact quoted amount and keeps the requirement in the payload', async () => {
  const account = {
    address: '0xf2C7A04a9dFC2cCa8d22975C107857cC27AB4411',
    async signTypedData({ message }) {
      assert.equal(message.value, 1000n);
      return `0x${'11'.repeat(65)}`;
    },
  };
  const encoded = await signExactPayment(baseRequirement, account, 1700000000);
  const payment = JSON.parse(Buffer.from(encoded, 'base64').toString('utf8'));
  assert.equal(payment.x402Version, 2);
  assert.deepEqual(payment.accepted, baseRequirement);
  assert.equal(payment.payload.authorization.value, '1000');
  assert.equal(payment.payload.authorization.validBefore, '1700000060');
  assert.match(payment.payload.signature, /^0x[0-9a-f]{130}$/);
});

test('rejects a different network before signing', () => {
  assert.throws(() => selectExactBaseRequirement(challenge({ network: 'eip155:1' })), /No exact Base payment option/);
});

test('default ceilings are the expected quote: 1000 units and 60 seconds', () => {
  assert.equal(MAX_AMOUNT_UNITS, 1000n);
  assert.equal(MAX_TIMEOUT_SECONDS, 60);
  assert.deepEqual(DEFAULT_CEILINGS, { maxAmountUnits: 1000n, maxTimeoutSeconds: 60 });
  assert.deepEqual(selectExactBaseRequirement(challenge()).amount, '1000');
});

test('refuses a quoted amount above the ceiling before anything is signed', () => {
  assert.throws(() => selectExactBaseRequirement(challenge({ amount: '1001' })), /above the operator ceiling/);
  assert.throws(() => selectExactBaseRequirement(challenge({ amount: '1000000' })), /above the operator ceiling/);
});

test('refuses a quoted timeout above the ceiling', () => {
  assert.throws(() => selectExactBaseRequirement(challenge({ maxTimeoutSeconds: 61 })), /timeout .* above the operator ceiling/);
});

test('an operator may raise a ceiling explicitly and the raised value is enforced', () => {
  const ceilings = resolveCeilings({ NURI_PAY_MAX_AMOUNT_UNITS: '2500', NURI_PAY_MAX_TIMEOUT_SECONDS: '120' });
  assert.deepEqual(ceilings, { maxAmountUnits: 2500n, maxTimeoutSeconds: 120 });
  assert.equal(selectExactBaseRequirement(challenge({ amount: '2500', maxTimeoutSeconds: 120 }), ceilings).amount, '2500');
  assert.throws(() => selectExactBaseRequirement(challenge({ amount: '2501' }), ceilings), /above the operator ceiling/);
});

test('a malformed or non-positive ceiling fails closed instead of opening the limit', () => {
  for (const bad of ['', ' ', 'abc', '1e3', '1000.0', ' 1000', '-1', '0', '0x10', 'Infinity', 'NaN']) {
    assert.throws(() => resolveCeilings({ NURI_PAY_MAX_AMOUNT_UNITS: bad }), /NURI_PAY_MAX_AMOUNT_UNITS/, `amount ${JSON.stringify(bad)}`);
    assert.throws(() => resolveCeilings({ NURI_PAY_MAX_TIMEOUT_SECONDS: bad }), /NURI_PAY_MAX_TIMEOUT_SECONDS/, `timeout ${JSON.stringify(bad)}`);
  }
});

test('ceilings without the env vars fall back to the safe defaults, never to unlimited', () => {
  assert.deepEqual(resolveCeilings({}), DEFAULT_CEILINGS);
  assert.deepEqual(resolveCeilings({ NURI_PAY_MAX_AMOUNT_UNITS: undefined }), DEFAULT_CEILINGS);
});

test('reports only a well-formed request id from a response', () => {
  const responseWith = (value) => ({ headers: { get: (name) => (name.toLowerCase() === 'x-request-id' ? value : null) } });
  const id = '3f1c9b2e-7a4d-4c3e-9f2a-0b1c2d3e4f5a';
  assert.equal(requestIdFrom(responseWith(id)), id);
  assert.equal(requestIdFrom(responseWith('')), undefined);
  assert.equal(requestIdFrom(responseWith(null)), undefined);
  // Control characters, escape sequences and newlines never reach the terminal.
  assert.equal(requestIdFrom(responseWith('\x1b[31mred\x1b[0m')), undefined);
  assert.equal(requestIdFrom(responseWith('abc\r\nWallet: injected')), undefined);
  assert.equal(requestIdFrom(responseWith('a'.repeat(129))), undefined);
  assert.equal(requestIdFrom(responseWith(' id ')), undefined);
});

// End to end through run() with every external effect stubbed: fetch, the RPC
// client and the signer. The key below is a synthetic pattern, never funded.
const syntheticWallet = { address: '0xf2C7A04a9dFC2cCa8d22975C107857cC27AB4411', privateKey: `0x${'22'.repeat(32)}` };
const challengeId = '3f1c9b2e-7a4d-4c3e-9f2a-0b1c2d3e4f5a';
const encode = (value) => Buffer.from(JSON.stringify(value)).toString('base64');
const response = (status, headers = {}, body = '{}') => ({ status, ok: status >= 200 && status < 300, headers: { get: (name) => headers[name.toLowerCase()] ?? null }, text: async () => body });

async function withRunStubs({ challenge, paid, log }, fn) {
  const original = { fetch: globalThis.fetch, stub: globalThis.__nuriStub, log: console.log };
  const calls = [];
  await writeFile(join(walletDir, 'key.json'), JSON.stringify(syntheticWallet));
  globalThis.__nuriStub = {
    account: () => ({ address: syntheticWallet.address, signTypedData: async () => `0x${'33'.repeat(65)}` }),
    readContract: async () => 10n ** 18n,
  };
  globalThis.fetch = async (url, init) => {
    calls.push({ url, headers: init.headers });
    return init.headers['PAYMENT-SIGNATURE'] ? paid : challenge;
  };
  console.log = (line) => log.push(line);
  try {
    return await fn(calls);
  } finally {
    globalThis.fetch = original.fetch;
    globalThis.__nuriStub = original.stub;
    console.log = original.log;
  }
}

test('run prints the challenge request id and ceilings before signing, then the paid request id', async () => {
  const log = [];
  const code = await withRunStubs({
    log,
    challenge: response(402, { 'payment-required': encode({ accepts: [baseRequirement] }), 'x-request-id': challengeId }),
    paid: response(200, { 'payment-response': encode({ success: true, transaction: '0xsynthetic' }), 'x-request-id': 'paid-1' }, JSON.stringify({ choices: [{ message: { content: 'PAYMENT_OK' } }] })),
  }, async (calls) => {
    const result = await run();
    assert.equal(result, 0);
    assert.equal(calls.length, 2);
    assert.match(log[log.indexOf(`Challenge request ID: ${challengeId}`) + 1], /Quoted payment: 1000 atomic USDC units \(ceiling 1000\)/);
    assert.ok(log.indexOf(`Challenge request ID: ${challengeId}`) < log.indexOf('Released answer:'));
    assert.ok(log.includes('Paid request ID: paid-1'));
    return result;
  });
  assert.equal(code, 0);
});

test('run refuses an over-ceiling quote and never signs or sends a payment', async () => {
  const log = [];
  const code = await withRunStubs({
    log,
    challenge: response(402, { 'payment-required': encode({ accepts: [{ ...baseRequirement, amount: '5000' }] }), 'x-request-id': challengeId }),
    paid: response(200),
  }, (calls) => run().catch((error) => ({ error, calls })));
  const { error, calls } = code;
  assert.match(error.message, /above the operator ceiling/);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].headers['PAYMENT-SIGNATURE'], undefined);
  assert.ok(!log.some((line) => /Released answer|Receipt/.test(line)));
});

test('run prints how to look up the payment when the paid request times out', async () => {
  const log = [];
  const timeout = Object.assign(new Error('The operation was aborted due to timeout'), { name: 'TimeoutError' });
  const outcome = await withRunStubs({
    log,
    challenge: response(402, { 'payment-required': encode({ accepts: [baseRequirement] }), 'x-request-id': challengeId }),
    // Headers arrived, then the body stalled past the signal: fetch resolves and
    // the body read rejects.
    paid: { ...response(200), text: () => Promise.reject(timeout) },
  }, (calls) => run({ ceilings: DEFAULT_CEILINGS }).then((result) => ({ result, calls })));
  assert.equal(outcome.result, 1);
  const { calls } = outcome;
  assert.equal(calls.length, 2);
  assert.ok(log.includes(`Challenge request ID: ${challengeId}`));
  assert.ok(log.includes('Paid request failed (timed out).'));
  const lookup = log.findIndex((line) => /nonce 0x[0-9a-f]{64}, valid before \d+ \(unix\)/.test(line));
  assert.ok(lookup > 0 && log.slice(lookup).some((line) => /nuri-session-forensics\.sh/.test(line)));
  assert.ok(log[lookup].includes(`payer ${syntheticWallet.address} -> ${baseRequirement.payTo}, 1000 atomic USDC units`));
  assert.ok(log.indexOf(`Challenge request ID: ${challengeId}`) < lookup);
});

test('run passes an explicitly raised ceiling through to the quote check', async () => {
  const log = [];
  const code = await withRunStubs({
    log,
    challenge: response(402, { 'payment-required': encode({ accepts: [{ ...baseRequirement, amount: '2500' }] }) }),
    paid: response(500, {}, '{"error":"x"}'),
  }, () => run({ ceilings: resolveCeilings({ NURI_PAY_MAX_AMOUNT_UNITS: '2500' }) }));
  assert.equal(code, 1);
  assert.ok(log.includes('Quoted payment: 2500 atomic USDC units (ceiling 2500)'));
  assert.ok(log.includes('Challenge request ID: none returned'));
});
