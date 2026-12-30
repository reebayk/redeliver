import { randomUUID } from 'node:crypto';
import Fastify from 'fastify';
import type pg from 'pg';
import { handleBuggy, type PaymentEvent, type SendEffect } from './buggy.js';
import { handleFixed, startOutboxWorker, type SendEffectWithKey } from './fixed.js';
import { sign, verify } from './signature.js';

export type HandlerMode = 'buggy' | 'fixed';
export type Config = { secret: string; effectUrl?: string; selfUrl: string; handlerMode?: HandlerMode };

export function buildApp(db: pg.Pool, config: Config) {
  const handlerMode: HandlerMode = config.handlerMode ?? 'buggy';
  const app = Fastify({ logger: true });

  // Signatures are checked against the exact bytes received, so keep the raw body.
  app.addContentTypeParser('application/json', { parseAs: 'string' }, (req, body, done) => {
    (req as { rawBody?: string }).rawBody = body as string;
    try { done(null, JSON.parse(body as string)); }
    catch { done(Object.assign(new Error('Invalid JSON'), { statusCode: 400 })); }
  });

  const sendWithKey: SendEffectWithKey = async (kind, orderId, idempotencyKey) => {
    if (!config.effectUrl) return app.log.info({ kind, orderId, idempotencyKey }, 'effect');
    const headers: Record<string, string> = { 'content-type': 'application/json' };
    if (idempotencyKey) headers['idempotency-key'] = idempotencyKey;
    const res = await fetch(`${config.effectUrl}/${kind}`, {
      method: 'POST', headers,
      body: JSON.stringify({ order_id: orderId }), signal: AbortSignal.timeout(5000),
    });
    if (!res.ok) throw new Error(`effect ${kind} failed: ${res.status}`);
  };

  // Buggy mode intentionally sends effects without an Idempotency-Key header.
  const send: SendEffect = (kind, orderId) => sendWithKey(kind, orderId, '');

  if (handlerMode === 'fixed') {
    const stopOutbox = startOutboxWorker(db, sendWithKey, {
      onError: (err) => app.log.error({ err }, 'outbox worker failed'),
    });
    app.addHook('onClose', async () => { await stopOutbox(); });
  }

  app.get('/health', async () => { await db.query('SELECT 1'); return { ok: true }; });

  app.get('/api/products', async () =>
    (await db.query('SELECT id, name, price_cents FROM products ORDER BY id')).rows);

  app.post<{ Body: { items: { productId: number; qty: number }[] } }>('/api/orders', {
    schema: { body: { type: 'object', required: ['items'], properties: { items: {
      type: 'array', minItems: 1, maxItems: 20, items: { type: 'object', required: ['productId', 'qty'], properties: {
        productId: { type: 'integer', minimum: 1, maximum: 2147483647 }, qty: { type: 'integer', minimum: 1, maximum: 99 } } } } } } },
  }, async (req, reply) => {
    const { items } = req.body;
    const found = await db.query('SELECT id, price_cents FROM products WHERE id = ANY($1)', [items.map((i) => i.productId)]);
    const price = new Map<number, number>(found.rows.map((r) => [r.id, r.price_cents]));
    if (items.some((i) => !price.has(i.productId))) return reply.code(400).send({ error: 'Unknown product' });

    // The server calculates the total. Never trust a price from the browser.
    const total = items.reduce((sum, i) => sum + price.get(i.productId)! * i.qty, 0);
    const id = `ord_${randomUUID()}`;
    const client = await db.connect();
    try {
      await client.query('BEGIN');
      await client.query('INSERT INTO orders (id, total_cents) VALUES ($1, $2)', [id, total]);
      for (const i of items)
        await client.query('INSERT INTO order_items VALUES ($1, $2, $3)', [id, i.productId, i.qty]);
      await client.query('COMMIT');
    } catch (err) {
      await client.query('ROLLBACK');
      throw err;
    } finally {
      client.release();
    }
    return reply.code(201).send({ id, status: 'pending', total_cents: total });
  });

  const findOrder = async (id: string) =>
    (await db.query('SELECT id, status, total_cents FROM orders WHERE id = $1', [id])).rows[0];

  app.get<{ Params: { id: string } }>('/api/orders/:id', async (req, reply) =>
    (await findOrder(req.params.id)) ?? reply.code(404).send({ error: 'Order not found' }));

  // The fake payment provider: signs an event and sends it to our own webhook.
  app.post<{ Params: { id: string } }>('/api/orders/:id/pay', async (req, reply) => {
    const order = await findOrder(req.params.id);
    if (!order) return reply.code(404).send({ error: 'Order not found' });
    if (order.status !== 'pending') return reply.code(409).send({ error: 'Order is not pending' });
    const body = JSON.stringify({ id: `evt_${randomUUID()}`, type: 'payment.succeeded',
      data: { order_id: order.id, amount_cents: order.total_cents } });
    const ts = String(Math.floor(Date.now() / 1000));
    const res = await fetch(`${config.selfUrl}/webhooks/payments`, {
      method: 'POST', body,
      headers: { 'content-type': 'application/json', 'x-timestamp': ts, 'x-signature': sign(config.secret, ts, body) },
    });
    if (!res.ok) return reply.code(502).send({ error: 'Payment notification failed' });
    return findOrder(order.id);
  });

  app.post('/webhooks/payments', async (req, reply) => {
    const raw = (req as { rawBody?: string }).rawBody ?? '';
    const ts = String(req.headers['x-timestamp'] ?? '');
    const signature = String(req.headers['x-signature'] ?? '');
    if (!verify(config.secret, ts, raw, signature)) return reply.code(401).send({ error: 'Bad signature' });

    const event = req.body as PaymentEvent;
    if (typeof event?.id !== 'string' || typeof event.data?.order_id !== 'string' ||
        !['payment.succeeded', 'payment.refunded'].includes(event.type))
      return reply.code(400).send({ error: 'Bad event' });
    if (!(await findOrder(event.data.order_id))) return reply.code(404).send({ error: 'Order not found' });

    if (handlerMode === 'fixed') {
      const found = await handleFixed(db, event);
      if (!found) return reply.code(404).send({ error: 'Order not found' });
    } else {
      await handleBuggy(db, event, send);
    }
    return { received: true };
  });

  return app;
}
