import type pg from 'pg';
import type { PaymentEvent } from './buggy.js';

export type EffectKind = 'shipment' | 'receipt_email';
export type SendEffectWithKey = (kind: EffectKind, orderId: string, idempotencyKey: string) => Promise<void>;

export type OutboxWorkerOptions = {
  intervalMs?: number;
  onError?: (err: unknown) => void;
};

/**
 * Transactional, idempotent webhook handler.
 * Returns false only when the referenced order does not exist (transaction rolled back).
 */
export async function handleFixed(db: pg.Pool, event: PaymentEvent): Promise<boolean> {
  const client = await db.connect();
  try {
    await client.query('BEGIN');

    const inserted = await client.query(
      'INSERT INTO processed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING',
      [event.id],
    );
    if (!inserted.rowCount) {
      await client.query('COMMIT');
      return true;
    }

    const found = await client.query('SELECT status FROM orders WHERE id = $1 FOR UPDATE', [
      event.data.order_id,
    ]);
    if (!found.rowCount) {
      await client.query('ROLLBACK');
      return false;
    }

    const status = found.rows[0].status as 'pending' | 'paid' | 'refunded';
    if (event.type === 'payment.succeeded') {
      if (status === 'pending') {
        await client.query("UPDATE orders SET status = 'paid' WHERE id = $1", [event.data.order_id]);
        await client.query(
          `INSERT INTO outbox (order_id, kind, status)
           VALUES ($1, 'shipment', 'pending'), ($1, 'receipt_email', 'pending')
           ON CONFLICT (order_id, kind) DO NOTHING`,
          [event.data.order_id],
        );
      }
      // If already refunded (or already paid), leave order state and outbox unchanged.
    } else if (status === 'pending' || status === 'paid') {
      await client.query("UPDATE orders SET status = 'refunded' WHERE id = $1", [event.data.order_id]);
      await client.query(
        "UPDATE outbox SET status = 'cancelled' WHERE order_id = $1 AND status = 'pending'",
        [event.data.order_id],
      );
    }

    await client.query('COMMIT');
    return true;
  } catch (err) {
    await client.query('ROLLBACK').catch(() => {});
    throw err;
  } finally {
    client.release();
  }
}

/**
 * Claims and delivers up to `limit` pending outbox rows, one row per transaction.
 * Delivery is at-least-once: if the process crashes after `send` succeeds and before
 * the UPDATE commits, the row stays pending and will be resent with the same Idempotency-Key.
 */
export async function flushOutbox(db: pg.Pool, send: SendEffectWithKey, limit = 10): Promise<number> {
  let sent = 0;

  for (let i = 0; i < limit; i++) {
    const client = await db.connect();
    let row: { id: number; order_id: string; kind: EffectKind } | undefined;
    try {
      await client.query('BEGIN');
      const claimed = await client.query<{ id: number; order_id: string; kind: EffectKind }>(
        `SELECT id, order_id, kind
         FROM outbox
         WHERE status = 'pending'
         ORDER BY id
         LIMIT 1
         FOR UPDATE SKIP LOCKED`,
      );
      row = claimed.rows[0];
      if (!row) {
        await client.query('COMMIT');
        break;
      }

      const idempotencyKey = `${row.order_id}:${row.kind}`;
      await send(row.kind, row.order_id, idempotencyKey);
      await client.query("UPDATE outbox SET status = 'sent' WHERE id = $1", [row.id]);
      await client.query('COMMIT');
      sent++;
    } catch (err) {
      await client.query('ROLLBACK').catch(() => {});
      throw err;
    } finally {
      client.release();
    }
  }

  return sent;
}

export function startOutboxWorker(
  db: pg.Pool,
  send: SendEffectWithKey,
  options: OutboxWorkerOptions = {},
): () => Promise<void> {
  const intervalMs = options.intervalMs ?? 100;
  let stopped = false;
  let timer: NodeJS.Timeout | undefined;
  let inFlight: Promise<void> | undefined;

  const schedule = () => {
    if (stopped) return;
    timer = setTimeout(() => {
      timer = undefined;
      inFlight = (async () => {
        try {
          await flushOutbox(db, send);
        } catch (err) {
          options.onError?.(err);
        } finally {
          inFlight = undefined;
          schedule();
        }
      })();
    }, intervalMs);
    timer.unref();
  };

  schedule();

  return async () => {
    stopped = true;
    if (timer) {
      clearTimeout(timer);
      timer = undefined;
    }
    if (inFlight) await inFlight;
  };
}
