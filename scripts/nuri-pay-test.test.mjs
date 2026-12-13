import assert from 'node:assert/strict';
import { test } from 'node:test';
import { NETWORK, USDC, selectExactBaseRequirement, signExactPayment } from './nuri-pay-test.mjs';

const baseRequirement = {
  scheme: 'exact',
  network: NETWORK,
  amount: '1000',
  asset: USDC,
  payTo: '0xd353663587c3eFbeF566cbA5527D755D624E0205',
  maxTimeoutSeconds: 60,
  extra: { name: 'USD Coin', version: '2' },
};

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
  assert.throws(() => selectExactBaseRequirement({ accepts: [{ ...baseRequirement, network: 'eip155:1' }] }), /No exact Base payment option/);
});
