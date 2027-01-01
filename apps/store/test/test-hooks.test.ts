import { readFile } from 'node:fs/promises';
import pg from 'pg';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { buildApp } from '../src/app.js';

// Needs a throwaway database: set TEST_DATABASE_URL.
describe.skipIf(!process.env.TEST_DATABASE_URL)('test hooks', () => {
  let db: pg.Pool;

  beforeAll(async () => {
    db = new pg.Pool({ connectionString: process.env.TEST_DATABASE_URL });
    await db.query(await readFile(new URL('../migrations/001_init.sql', import.meta.url), 'utf8'));
  });

  afterAll(async () => {
    await db.end();
  });

  it('returns 404 when TEST_HOOKS is disabled (default)', async () => {
    const app = buildApp(db, { secret: 'test', selfUrl: 'http://127.0.0.1:0' });
    await app.ready();
    try {
      const reset = await app.inject({ method: 'POST', url: '/__test__/reset', payload: {} });
      const state = await app.inject({ method: 'GET', url: '/__test__/state' });
      expect(reset.statusCode).toBe(404);
      expect(state.statusCode).toBe(404);
    } finally {
      await app.close();
    }
  });

  it('resets test state, seeds fixture orders, preserves products, and reports state when enabled', async () => {
    const app = buildApp(db, { secret: 'test', selfUrl: 'http://127.0.0.1:0', testHooks: true });
    await app.ready();
    try {
      const productsBefore = (await app.inject('/api/products')).json();
      expect(productsBefore.length).toBeGreaterThanOrEqual(3);

      // Seed arbitrary mutable state.
      await db.query("INSERT INTO orders (id, status, total_cents) VALUES ('ord_old', 'paid', 999) ON CONFLICT DO NOTHING");
      await db.query("INSERT INTO processed_events (event_id) VALUES ('evt_old') ON CONFLICT DO NOTHING");
      await db.query("INSERT INTO outbox (order_id, kind, status) VALUES ('ord_old', 'shipment', 'sent') ON CONFLICT DO NOTHING");

      const reset = await app.inject({
        method: 'POST',
        url: '/__test__/reset',
        payload: {
          orders: [
            { id: 'ord_1', total_cents: 1200 },
            { id: 'ord_2', total_cents: 1800 },
          ],
        },
      });
      expect(reset.statusCode).toBe(200);
      expect(reset.json()).toEqual({ ok: true, orders: 2 });

      const stateRes = await app.inject({ method: 'GET', url: '/__test__/state' });
      expect(stateRes.statusCode).toBe(200);
      expect(stateRes.json()).toEqual({
        orders: {
          ord_1: { id: 'ord_1', status: 'pending', total_cents: 1200 },
          ord_2: { id: 'ord_2', status: 'pending', total_cents: 1800 },
        },
        processed_events: [],
        outbox: [],
      });

      // Product catalog must remain intact after reset.
      const productsAfter = (await app.inject('/api/products')).json();
      expect(productsAfter).toEqual(productsBefore);
    } finally {
      await app.close();
    }
  });

  it('reports actual inserted fixture order count when duplicate IDs are sent', async () => {
    const app = buildApp(db, { secret: 'test', selfUrl: 'http://127.0.0.1:0', testHooks: true });
    await app.ready();
    try {
      const reset = await app.inject({
        method: 'POST',
        url: '/__test__/reset',
        payload: {
          orders: [
            { id: 'ord_dup', total_cents: 1200 },
            { id: 'ord_dup', total_cents: 1200 },
          ],
        },
      });
      expect(reset.statusCode).toBe(200);
      expect(reset.json()).toEqual({ ok: true, orders: 1 });
    } finally {
      await app.close();
    }
  });
});
