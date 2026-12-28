// DELIBERATELY BROKEN. Redeliver exists to catch these bugs. Do not "fix" this file:
// the correct version is task T3.3 and goes in fixed.ts.
import type pg from 'pg';

export type PaymentEvent = { id: string; type: 'payment.succeeded' | 'payment.refunded'; data: { order_id: string } };
export type SendEffect = (kind: 'shipment' | 'receipt_email', orderId: string) => Promise<void>;

export async function handleBuggy(db: pg.Pool, event: PaymentEvent, send: SendEffect): Promise<void> {
  // Bug 1: check-then-act, so concurrent duplicates both pass.
  const seen = await db.query('SELECT 1 FROM processed_events WHERE event_id = $1', [event.id]);
  if (seen.rowCount) return;

  if (event.type === 'payment.succeeded') {
    // Bug 2: effects run before anything is recorded, so a crash repeats them.
    await send('shipment', event.data.order_id);
    await send('receipt_email', event.data.order_id);
    // Bug 3: overwrites 'refunded' if the refund arrived first.
    await db.query("UPDATE orders SET status = 'paid' WHERE id = $1", [event.data.order_id]);
  } else {
    await db.query("UPDATE orders SET status = 'refunded' WHERE id = $1", [event.data.order_id]);
  }
  await db.query('INSERT INTO processed_events (event_id) VALUES ($1) ON CONFLICT DO NOTHING', [event.id]);
}
