#!/usr/bin/env node
// Pay one synthetic x402 inference request from the throwaway test wallet.
// viem is installed privately in ~/.nuri-test-wallet, outside this repository.
import { readFile } from 'node:fs/promises';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const walletDir = process.env.NURI_TEST_WALLET_DIR || join(homedir(), '.nuri-test-wallet');
const { privateKeyToAccount } = await import(
  pathToFileURL(join(walletDir, 'node_modules/viem/_esm/accounts/index.js')).href
);
const { createPublicClient, getAddress, http, parseAbi, toHex } = await import(
  pathToFileURL(join(walletDir, 'node_modules/viem/_esm/index.js')).href
);

export const ENDPOINT = 'https://auto.paymentrequired.com/v1/chat/completions';
export const NETWORK = 'eip155:8453';
export const USDC = '0x833589fcd6edb6e08f4c7c32d4f71b54bda02913';
// Operator ceilings. The defaults are the expected quote (1000 atomic USDC units,
// 60 s). A quoted amount or timeout above them is refused before signing.
export const MAX_AMOUNT_UNITS = 1000n;
export const MAX_TIMEOUT_SECONDS = 60;
export const DEFAULT_CEILINGS = { maxAmountUnits: MAX_AMOUNT_UNITS, maxTimeoutSeconds: MAX_TIMEOUT_SECONDS };
const addressPattern = /^0x[0-9a-fA-F]{40}$/;
const amountPattern = /^[0-9]+$/;
const ceilingPattern = /^[1-9][0-9]*$/;
const requestIdPattern = /^[A-Za-z0-9._-]{1,128}$/;
const balanceOf = parseAbi(['function balanceOf(address account) view returns (uint256)']);

// Fail closed: an unset variable keeps the default ceiling; a set but empty,
// malformed or non-positive one is an error, never a silent fall back to an
// unlimited payment.
export function resolveCeilings(env = process.env) {
  const parse = (name, fallback) => {
    const raw = env[name];
    if (raw === undefined) return fallback;
    if (!ceilingPattern.test(raw)) throw new Error(`${name} must be a positive integer, got ${JSON.stringify(raw)}`);
    return BigInt(raw);
  };
  const maxAmountUnits = parse('NURI_PAY_MAX_AMOUNT_UNITS', MAX_AMOUNT_UNITS);
  const maxTimeoutSeconds = Number(parse('NURI_PAY_MAX_TIMEOUT_SECONDS', BigInt(MAX_TIMEOUT_SECONDS)));
  if (!Number.isSafeInteger(maxTimeoutSeconds)) throw new Error('NURI_PAY_MAX_TIMEOUT_SECONDS is too large');
  return { maxAmountUnits, maxTimeoutSeconds };
}

// The request id is read from an untrusted response and printed to a terminal, so
// only a plain token is reported; anything else is treated as absent.
export function requestIdFrom(response) {
  const value = response?.headers?.get?.('x-request-id');
  return typeof value === 'string' && requestIdPattern.test(value) ? value : undefined;
}

export function selectExactBaseRequirement(challenge, ceilings = DEFAULT_CEILINGS) {
  const accepts = challenge?.accepts;
  if (!Array.isArray(accepts)) throw new Error('Challenge has no accepts list');
  const requirement = accepts.find((item) => item?.scheme === 'exact' && item?.network === NETWORK);
  if (!requirement) throw new Error('No exact Base payment option');
  if (!amountPattern.test(requirement.amount)) throw new Error('Invalid payment amount');
  if (BigInt(requirement.amount) <= 0n) throw new Error('Payment amount must be positive');
  if (BigInt(requirement.amount) > ceilings.maxAmountUnits) {
    throw new Error(`Quoted amount ${requirement.amount} is above the operator ceiling ${ceilings.maxAmountUnits}; refusing to pay`);
  }
  if (!addressPattern.test(requirement.asset) || getAddress(requirement.asset) !== getAddress(USDC)) {
    throw new Error('Payment asset is not Base USDC');
  }
  if (!addressPattern.test(requirement.payTo)) throw new Error('Invalid payment recipient');
  if (requirement.extra?.name !== 'USD Coin' || requirement.extra?.version !== '2') {
    throw new Error('Unsupported USDC signing domain');
  }
  if (!Number.isInteger(requirement.maxTimeoutSeconds) || requirement.maxTimeoutSeconds <= 0) {
    throw new Error('Invalid payment timeout');
  }
  if (requirement.maxTimeoutSeconds > ceilings.maxTimeoutSeconds) {
    throw new Error(`Quoted timeout ${requirement.maxTimeoutSeconds}s is above the operator ceiling ${ceilings.maxTimeoutSeconds}s; refusing to pay`);
  }
  return { ...requirement, asset: getAddress(requirement.asset), payTo: getAddress(requirement.payTo) };
}

export async function signExactPayment(requirement, account, now = Math.floor(Date.now() / 1000)) {
  const authorization = {
    from: account.address,
    to: requirement.payTo,
    value: requirement.amount,
    validAfter: '0',
    validBefore: String(now + requirement.maxTimeoutSeconds),
    nonce: toHex(globalThis.crypto.getRandomValues(new Uint8Array(32))),
  };
  const signature = await account.signTypedData({
    domain: {
      name: requirement.extra.name,
      version: requirement.extra.version,
      chainId: 8453,
      verifyingContract: requirement.asset,
    },
    types: {
      TransferWithAuthorization: [
        { name: 'from', type: 'address' },
        { name: 'to', type: 'address' },
        { name: 'value', type: 'uint256' },
        { name: 'validAfter', type: 'uint256' },
        { name: 'validBefore', type: 'uint256' },
        { name: 'nonce', type: 'bytes32' },
      ],
    },
    primaryType: 'TransferWithAuthorization',
    message: {
      from: getAddress(authorization.from),
      to: getAddress(authorization.to),
      value: BigInt(authorization.value),
      validAfter: BigInt(authorization.validAfter),
      validBefore: BigInt(authorization.validBefore),
      nonce: authorization.nonce,
    },
  });
  return Buffer.from(JSON.stringify({ x402Version: 2, accepted: requirement, payload: { authorization, signature } }))
    .toString('base64');
}

function answerFrom(body) {
  try {
    const response = JSON.parse(body);
    const message = response.choices?.[0]?.message;
    if (typeof message?.content === 'string') return message.content;
    if (Array.isArray(message?.content)) {
      return message.content.filter((part) => part?.type === 'text').map((part) => part.text).join('\n');
    }
    return body;
  } catch {
    return body;
  }
}

export async function run({ dryRun = false, prompt = 'Reply with exactly: PAYMENT_OK', ceilings = resolveCeilings() } = {}) {
  const wallet = JSON.parse(await readFile(join(walletDir, 'key.json'), 'utf8'));
  if (!addressPattern.test(wallet.address) || !/^0x[0-9a-fA-F]{64}$/.test(wallet.privateKey)) {
    throw new Error('Invalid test wallet file');
  }
  const account = privateKeyToAccount(wallet.privateKey);
  if (getAddress(account.address) !== getAddress(wallet.address)) throw new Error('Wallet address mismatch');
  const rpcUrl = process.env.BASE_RPC_URL || 'https://mainnet.base.org';
  const client = createPublicClient({ chain: { id: 8453, name: 'Base', nativeCurrency: { name: 'Ether', symbol: 'ETH', decimals: 18 }, rpcUrls: { default: { http: [rpcUrl] } } }, transport: http(rpcUrl) });
  const requestBody = JSON.stringify({ model: 'auto', messages: [{ role: 'user', content: prompt }], stream: false });
  const challengeResponse = await fetch(ENDPOINT, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: requestBody, signal: AbortSignal.timeout(60000) });
  if (challengeResponse.status !== 402) throw new Error(`Expected a 402 challenge, got HTTP ${challengeResponse.status}`);
  const encodedChallenge = challengeResponse.headers.get('payment-required');
  if (!encodedChallenge) throw new Error('402 response has no PAYMENT-REQUIRED header');
  const challengeRequestId = requestIdFrom(challengeResponse);
  const requirement = selectExactBaseRequirement(JSON.parse(Buffer.from(encodedChallenge, 'base64').toString('utf8')), ceilings);
  console.log(`Wallet: ${account.address}`);
  console.log(`Challenge request ID: ${challengeRequestId ?? 'none returned'}`);
  console.log(`Quoted payment: ${requirement.amount} atomic USDC units (ceiling ${ceilings.maxAmountUnits})`);
  console.log(`Quoted timeout: ${requirement.maxTimeoutSeconds}s (ceiling ${ceilings.maxTimeoutSeconds}s)`);
  const balance = await client.readContract({ address: USDC, abi: balanceOf, functionName: 'balanceOf', args: [account.address] });
  console.log(`USDC balance: ${balance.toString()} atomic units`);
  if (balance < BigInt(requirement.amount)) {
    console.log('Insufficient balance; no payment was sent. Fund this wallet first.');
    return 2;
  }
  if (dryRun) {
    console.log('Dry run: payment signing and sending skipped.');
    return 0;
  }
  const payment = await signExactPayment(requirement, account);
  const authorization = JSON.parse(Buffer.from(payment, 'base64').toString('utf8')).payload.authorization;
  let paidResponse;
  let paidBody;
  try {
    paidResponse = await fetch(ENDPOINT, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', 'PAYMENT-SIGNATURE': payment },
      body: requestBody,
      signal: AbortSignal.timeout(120000),
    });
    // The same signal covers the body: a stream that stalls after the headers is
    // just as lost as a connect timeout.
    paidBody = await paidResponse.text();
  } catch (error) {
    // The signature was already sent, so the payment may still settle without a
    // receipt reaching us. Record enough to reconcile it; the authorization itself
    // expires at validBefore, which bounds the exposure.
    // Only the error class is printed; the message can embed resolver output.
    const reason = error?.name === 'TimeoutError' || error?.name === 'AbortError' ? 'timed out' : 'network error';
    console.log(`Paid request failed (${reason}).`);
    console.log('The signed payment may still have settled. To look it up, correlate the challenge request ID above and this authorization:');
    console.log(`  payer ${authorization.from} -> ${authorization.to}, ${authorization.value} atomic USDC units, nonce ${authorization.nonce}, valid before ${authorization.validBefore} (unix)`);
    console.log('On the router host, run scripts/nuri-session-forensics.sh over the window around validBefore, or check the on-chain EIP-3009 authorization nonce for the payer.');
    return 1;
  }
  const paidRequestId = requestIdFrom(paidResponse);
  console.log(`HTTP status: ${paidResponse.status}`);
  console.log(`Paid request ID: ${paidRequestId ?? 'none returned'}`);
  if (!paidResponse.ok) {
    console.log(`Payment rejected or unavailable: ${paidBody}`);
    return 1;
  }
  const encodedReceipt = paidResponse.headers.get('payment-response');
  if (!encodedReceipt) throw new Error('Inference returned without a PAYMENT-RESPONSE receipt');
  const receipt = JSON.parse(Buffer.from(encodedReceipt, 'base64').toString('utf8'));
  console.log('Released answer:');
  console.log(answerFrom(paidBody));
  console.log(`Receipt: ${JSON.stringify(receipt, null, 2)}`);
  if (receipt.success !== true || !receipt.transaction) throw new Error('Receipt does not confirm settlement');
  console.log(`Base transaction: ${receipt.transaction}`);
  return 0;
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  const args = process.argv.slice(2);
  const dryRun = args.includes('--dry-run');
  if (args.some((arg) => arg.startsWith('--') && arg !== '--dry-run')) {
    console.error('Usage: node scripts/nuri-pay-test.mjs [--dry-run] [prompt]');
    process.exitCode = 2;
  } else {
    const prompt = args.filter((arg) => arg !== '--dry-run').join(' ') || undefined;
    run({ dryRun, ...(prompt ? { prompt } : {}) }).then((code) => { process.exitCode = code; }).catch((error) => {
      console.error(error instanceof Error ? error.message : String(error));
      process.exitCode = 1;
    });
  }
}
