import { randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import pg from 'pg';
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from 'vitest';
import { buildApp } from '../src/app.js';
import type { PaymentEvent } from '../src/buggy.js';
import { flushOutbox, handleFixed, type EffectKind } from '../src/fixed.js';
import { sign } from '../src/signature.js';

type RecordedRequest = { kind: string; orderId: string; idempotencyKey?: string };

function startMockSink() {
  const received: RecordedRequest[] = [];
  const uniqueByKey = new Map<string, RecordedRequest>();
  let failNextShipment = false;
  let server: Server;

  const listen = async (): Promise<string> => {
    server = createServer((req, res) => {
      let body = '';
      req.setEncoding('utf8');
      req.on('data', (chunk) => { body += chunk; });
      req.on('end', () => {
        const kind = (req.url ?? '').replace(/^\//, '');
        const parsed = JSON.parse(body || '{}') as { order_id: string };
        const keyHeader = req.headers['idempotency-key'];
        const idempotencyKey = typeof keyHeader === 'string' && keyHeader.length > 0 ? keyHeader : undefined;

        const entry: RecordedRequest = { kind, orderId: parsed.order_id, idempotencyKey };
        received.push(entry);

        // Simulate a well-behaved downstream service that deduplicates by Idempotency-Key.
        // If no key is provided, every request is treated as a distinct side effect.
        const mapKey = idempotencyKey ?? `nokey:${received.length}`;
        if (!uniqueByKey.has(mapKey)) uniqueByKey.set(mapKey, entry);

        if (failNextShipment && kind === 'shipment') {
          failNextShipment = false;
          res.writeHead(500, { 'content-type': 'application/json' });
          res.end(JSON.stringify({ error: 'simulated crash before response' }));
          return;
        }

        res.writeHead(200, { 'content-type': 'application/json' });
        res.end(JSON.stringify({ ok: true }));
      });
    });

    await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
    const { port } = server.address() as AddressInfo;
    return `http://127.0.0.1:${port}`;
  };

  return {
    listen,
    close: () => new Promise<void>((resolve, reject) => server.close((err) => (err ? reject(err) : resolve()))),
    reset: () => {
      received.length = 0;
      uniqueByKey.clear();
      failNextShipment = false;
    },
    failNextShipmentOnce: () => { failNextShipment = true; },
    received,
    uniqueByKey,
  };
}

// Needs a throwaway database: set TEST_DATABASE_URL.
describe.skipIf(!process.env.TEST_DATABASE_URL)('fixed handler and outbox worker', () => {
  let db: pg.Pool;
  let sink: ReturnType<typeof startMockSink>;
  let sinkUrl: string;
  let testOrderIds: string[] = [];
  let testEventIds: string[] = [];

  const createOrder = async (): Promise<string> => {
    const id = `ord_${randomUUID()}`;
    testOrderIds.push(id);
    await db.query("INSERT INTO orders (id, status, total_cents) VALUES ($1, 'pending', 1200)", [id]);
    return id;
  };

  const trackEvent = (event: PaymentEvent): PaymentEvent => {
    testEventIds.push(event.id);
    return event;
  };

  const getStatus = async (orderId: string): Promise<string> =>
    (await db.query('SELECT status FROM orders WHERE id = $1', [orderId])).rows[0].status;

  const getOutbox = async (orderId: string) =>
    (await db.query<{ kind: EffectKind; status: string }>(
      'SELECT kind, status FROM outbox WHERE order_id = $1 ORDER BY kind',
      [orderId],
    )).rows;

  const sendToSink = async (kind: EffectKind, orderId: string, idempotencyKey: string) => {
    const res = await fetch(`${sinkUrl}/${kind}`, {
      method: 'POST',
      headers: { 'content-type': 'application/json', 'idempotency-key': idempotencyKey },
      body: JSON.stringify({ order_id: orderId }),
    });
    if (!res.ok) throw new Error(`sink error ${res.status}`);
  };

  beforeAll(async () => {
    db = new pg.Pool({ connectionString: process.env.TEST_DATABASE_URL });
    await db.query(await readFile(new URL('../migrations/001_init.sql', import.meta.url), 'utf8'));
    sink = startMockSink();
    sinkUrl = await sink.listen();
  });

  beforeEach(() => {
    testOrderIds = [];
    testEventIds = [];
    sink.reset();
  });

  afterEach(async () => {
    if (testOrderIds.length) {
      await db.query('DELETE FROM outbox WHERE order_id = ANY($1)', [testOrderIds]);
      await db.query('DELETE FROM orders WHERE id = ANY($1)', [testOrderIds]);
    }
    if (testEventIds.length) {
      await db.query('DELETE FROM processed_events WHERE event_id = ANY($1)', [testEventIds]);
    }
  });

  afterAll(async () => {
    await sink.close();
    await db.end();
  });

  it('handles sequential duplicate payment.succeeded events once', async () => {
    const orderId = await createOrder();
    const event = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.succeeded', data: { order_id: orderId } });

    expect(await handleFixed(db, event)).toBe(true);
    expect(await handleFixed(db, event)).toBe(true);

    expect(await getStatus(orderId)).toBe('paid');
    expect(await getOutbox(orderId)).toEqual([
      { kind: 'receipt_email', status: 'pending' },
      { kind: 'shipment', status: 'pending' },
    ]);

    expect(await flushOutbox(db, sendToSink)).toBe(2);
    expect(await flushOutbox(db, sendToSink)).toBe(0);

    expect(await getOutbox(orderId)).toEqual([
      { kind: 'receipt_email', status: 'sent' },
      { kind: 'shipment', status: 'sent' },
    ]);
    expect(sink.uniqueByKey.size).toBe(2);
    expect(sink.uniqueByKey.has(`${orderId}:shipment`)).toBe(true);
    expect(sink.uniqueByKey.has(`${orderId}:receipt_email`)).toBe(true);
  });

  it('handles concurrent duplicate payment.succeeded events without duplicates', async () => {
    const orderId = await createOrder();
    const event = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.succeeded', data: { order_id: orderId } });

    const results = await Promise.all(Array.from({ length: 20 }, () => handleFixed(db, event)));
    expect(results.every(Boolean)).toBe(true);

    expect(await getStatus(orderId)).toBe('paid');
    expect(await getOutbox(orderId)).toEqual([
      { kind: 'receipt_email', status: 'pending' },
      { kind: 'shipment', status: 'pending' },
    ]);

    const sentCounts = await Promise.all([
      flushOutbox(db, sendToSink),
      flushOutbox(db, sendToSink),
    ]);
    expect(sentCounts[0] + sentCounts[1]).toBe(2);
    expect(sink.received).toHaveLength(2);
    expect(sink.uniqueByKey.size).toBe(2);
  });

  it('does not overwrite refunded when payment.refunded arrives first', async () => {
    const orderId = await createOrder();
    const refund = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.refunded', data: { order_id: orderId } });
    const paid = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.succeeded', data: { order_id: orderId } });

    expect(await handleFixed(db, refund)).toBe(true);
    expect(await handleFixed(db, paid)).toBe(true);

    expect(await getStatus(orderId)).toBe('refunded');
    expect(await getOutbox(orderId)).toEqual([]);
    expect(await flushOutbox(db, sendToSink)).toBe(0);
    expect(sink.received).toHaveLength(0);
  });

  it('cancels unsent outbox rows when refunded before the worker flushes', async () => {
    const orderId = await createOrder();
    const paid = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.succeeded', data: { order_id: orderId } });
    const refund = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.refunded', data: { order_id: orderId } });

    await handleFixed(db, paid);
    await handleFixed(db, refund);

    expect(await getStatus(orderId)).toBe('refunded');
    expect(await getOutbox(orderId)).toEqual([
      { kind: 'receipt_email', status: 'cancelled' },
      { kind: 'shipment', status: 'cancelled' },
    ]);
    expect(await flushOutbox(db, sendToSink)).toBe(0);
    expect(sink.received).toHaveLength(0);
  });

  it('serializes concurrent payment.succeeded and payment.refunded with different event IDs', async () => {
    const orderId = await createOrder();
    const paid = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.succeeded', data: { order_id: orderId } });
    const refund = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.refunded', data: { order_id: orderId } });

    const results = await Promise.all([
      handleFixed(db, paid),
      handleFixed(db, refund),
    ]);
    expect(results).toEqual([true, true]);

    // In either lock order, the order must end refunded with zero deliverable effects.
    expect(await getStatus(orderId)).toBe('refunded');
    const rows = await getOutbox(orderId);
    expect(rows.length === 0 || rows.length === 2).toBe(true);
    if (rows.length === 2) {
      expect(rows).toEqual([
        { kind: 'receipt_email', status: 'cancelled' },
        { kind: 'shipment', status: 'cancelled' },
      ]);
    }
    expect(await flushOutbox(db, sendToSink)).toBe(0);
    expect(sink.received).toHaveLength(0);
  });

  it('retries failed outbox delivery with the same Idempotency-Key and sink deduplicates', async () => {
    const orderId = await createOrder();
    const paid = trackEvent({ id: `evt_${randomUUID()}`, type: 'payment.succeeded', data: { order_id: orderId } });
    await handleFixed(db, paid);

    // First shipment attempt reaches the sink (recorded under Idempotency-Key) but fails before mark-sent.
    sink.failNextShipmentOnce();
    await expect(flushOutbox(db, sendToSink)).rejects.toThrow('sink error 500');

    expect(await getOutbox(orderId)).toEqual([
      { kind: 'receipt_email', status: 'pending' },
      { kind: 'shipment', status: 'pending' },
    ]);

    // Retry sends shipment again with the identical Idempotency-Key, then receipt_email.
    expect(await flushOutbox(db, sendToSink)).toBe(2);
    expect(await getOutbox(orderId)).toEqual([
      { kind: 'receipt_email', status: 'sent' },
      { kind: 'shipment', status: 'sent' },
    ]);

    // Three HTTP deliveries occurred (at-least-once), but the idempotency-aware sink records two unique effects.
    expect(sink.received).toHaveLength(3);
    expect(sink.received[0]).toMatchObject({ kind: 'shipment', orderId, idempotencyKey: `${orderId}:shipment` });
    expect(sink.received[1]).toMatchObject({ kind: 'shipment', orderId, idempotencyKey: `${orderId}:shipment` });
    expect(sink.uniqueByKey.size).toBe(2);
  });

  it('rolls back and does not record processed_events if the order does not exist', async () => {
    const eventId = `evt_${randomUUID()}`;
    const event = trackEvent({ id: eventId, type: 'payment.succeeded', data: { order_id: 'ord_missing' } });

    expect(await handleFixed(db, event)).toBe(false);
    const seen = await db.query('SELECT 1 FROM processed_events WHERE event_id = $1', [eventId]);
    expect(seen.rowCount).toBe(0);
  });

  it('delivers signed webhook effects with Idempotency-Key via the app worker in fixed mode', async () => {
    const secret = 'test-fixed-secret';
    const app = buildApp(db, { secret, effectUrl: sinkUrl, selfUrl: 'http://127.0.0.1:0', handlerMode: 'fixed' });
    await app.ready();

    try {
      const orderId = await createOrder();
      const bad = await app.inject({ method: 'POST', url: '/webhooks/payments', payload: { id: 'x' } });
      expect(bad.statusCode).toBe(401);

      const eventId = `evt_${randomUUID()}`;
      testEventIds.push(eventId);
      const body = JSON.stringify({ id: eventId, type: 'payment.succeeded', data: { order_id: orderId } });
      const ts = String(Math.floor(Date.now() / 1000));
      const headers = { 'content-type': 'application/json', 'x-timestamp': ts, 'x-signature': sign(secret, ts, body) };

      const first = await app.inject({ method: 'POST', url: '/webhooks/payments', headers, payload: body });
      const dup = await app.inject({ method: 'POST', url: '/webhooks/payments', headers, payload: body });
      expect(first.statusCode).toBe(200);
      expect(dup.statusCode).toBe(200);
      expect(await getStatus(orderId)).toBe('paid');

      // Wait for the background outbox worker to deliver both effects (100 ms interval).
      const deadline = Date.now() + 3000;
      while (sink.uniqueByKey.size < 2 && Date.now() < deadline) {
        await new Promise((r) => setTimeout(r, 25));
      }

      expect(sink.uniqueByKey.size).toBe(2);
      expect(sink.uniqueByKey.has(`${orderId}:shipment`)).toBe(true);
      expect(sink.uniqueByKey.has(`${orderId}:receipt_email`)).toBe(true);
    } finally {
      await app.close();
    }
  });

  it('handles a signed payment.refunded webhook over HTTP in fixed mode', async () => {
    const secret = 'test-fixed-secret';
    const app = buildApp(db, { secret, effectUrl: sinkUrl, selfUrl: 'http://127.0.0.1:0', handlerMode: 'fixed' });
    await app.ready();

    try {
      const orderId = await createOrder();
      const eventId = `evt_${randomUUID()}`;
      testEventIds.push(eventId);
      const body = JSON.stringify({ id: eventId, type: 'payment.refunded', data: { order_id: orderId } });
      const ts = String(Math.floor(Date.now() / 1000));
      const headers = { 'content-type': 'application/json', 'x-timestamp': ts, 'x-signature': sign(secret, ts, body) };

      const res = await app.inject({ method: 'POST', url: '/webhooks/payments', headers, payload: body });
      expect(res.statusCode).toBe(200);
      expect(await getStatus(orderId)).toBe('refunded');
      expect(await getOutbox(orderId)).toEqual([]);
    } finally {
      await app.close();
    }
  });

  it('does not send Idempotency-Key in buggy mode (default)', async () => {
    const secret = 'test-buggy-secret';
    const app = buildApp(db, { secret, effectUrl: sinkUrl, selfUrl: 'http://127.0.0.1:0' });
    await app.ready();

    try {
      const orderId = await createOrder();
      const eventId = `evt_${randomUUID()}`;
      testEventIds.push(eventId);
      const body = JSON.stringify({ id: eventId, type: 'payment.succeeded', data: { order_id: orderId } });
      const ts = String(Math.floor(Date.now() / 1000));
      const headers = { 'content-type': 'application/json', 'x-timestamp': ts, 'x-signature': sign(secret, ts, body) };

      const res = await app.inject({ method: 'POST', url: '/webhooks/payments', headers, payload: body });
      expect(res.statusCode).toBe(200);
      expect(sink.received).toHaveLength(2);
      expect(sink.received.every((r) => r.idempotencyKey === undefined)).toBe(true);
    } finally {
      await app.close();
    }
  });
});
