import { readFile } from 'node:fs/promises';
import pg from 'pg';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { buildApp } from '../src/app.js';
import { sign, verify } from '../src/signature.js';

describe('signature', () => {
  const now = 1000;
  it('accepts a valid signature', () => expect(verify('s', '1000', '{}', sign('s', '1000', '{}'), now)).toBe(true));
  it('rejects a changed body', () => expect(verify('s', '1000', '{ }', sign('s', '1000', '{}'), now)).toBe(false));
  it('rejects an old timestamp', () => expect(verify('s', '1', '{}', sign('s', '1', '{}'), now)).toBe(false));
});

// Needs a throwaway database: set TEST_DATABASE_URL.
describe.skipIf(!process.env.TEST_DATABASE_URL)('store API', () => {
  let db: pg.Pool;
  let app: ReturnType<typeof buildApp>;

  beforeAll(async () => {
    db = new pg.Pool({ connectionString: process.env.TEST_DATABASE_URL });
    await db.query(await readFile(new URL('../migrations/001_init.sql', import.meta.url), 'utf8'));
    app = buildApp(db, { secret: 'test', selfUrl: 'http://127.0.0.1:3999' });
    await app.listen({ port: 3999, host: '127.0.0.1' });
  });
  afterAll(async () => { await app.close(); await db.end(); });

  const order = () => app.inject({ method: 'POST', url: '/api/orders', payload: { items: [{ productId: 1, qty: 2 }] } });

  it('is healthy', async () => expect((await app.inject('/health')).statusCode).toBe(200));
  it('calculates the total on the server', async () => expect((await order()).json().total_cents).toBe(2400));
  it('rejects a bad signature', async () => {
    const res = await app.inject({ method: 'POST', url: '/webhooks/payments', payload: { id: 'x' } });
    expect(res.statusCode).toBe(401);
  });
  it('marks an order paid', async () => {
    const { id } = (await order()).json();
    const res = await app.inject({ method: 'POST', url: `/api/orders/${id}/pay` });
    expect(res.json().status).toBe('paid');
  });
});
