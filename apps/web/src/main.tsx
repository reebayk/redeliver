import { StrictMode, useEffect, useState } from 'react';
import { createRoot } from 'react-dom/client';
import './style.css';

type Product = { id: number; name: string; price_cents: number };
type Order = { id: string; status: 'pending' | 'paid' | 'refunded'; total_cents: number };
const money = (cents: number) => `$${(cents / 100).toFixed(2)}`;

async function api<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init);
  if (!res.ok) throw new Error((await res.json().catch(() => ({}))).error ?? 'Request failed');
  return res.json();
}

function Store() {
  const [products, setProducts] = useState<Product[]>([]);
  const [qty, setQty] = useState<Record<number, number>>({});
  const [order, setOrder] = useState<Order>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const run = async (task: () => Promise<void>) => {
    setBusy(true); setError('');
    try { await task(); } catch (e) { setError((e as Error).message); } finally { setBusy(false); }
  };
  useEffect(() => { run(async () => setProducts(await api('/api/products'))); }, []);

  const items = products.filter((p) => qty[p.id] > 0).map((p) => ({ productId: p.id, qty: qty[p.id] }));
  const total = products.reduce((sum, p) => sum + p.price_cents * (qty[p.id] ?? 0), 0);

  return (
    <main>
      <h1>Redeliver Store</h1>
      <p>A demo shop. No real money moves.</p>
      {error && <p role="alert">{error}</p>}
      {order ? (
        <section>
          <h2>Your order is {order.status}</h2>
          <p>Total {money(order.total_cents)}</p>
          <p><small>{order.id}</small></p>
          {order.status === 'pending' && (
            <button disabled={busy} onClick={() => run(async () => setOrder(await api(`/api/orders/${order.id}/pay`, { method: 'POST' })))}>Pay now</button>
          )}{' '}
          <button className="quiet" onClick={() => { setOrder(undefined); setQty({}); }}>Start a new order</button>
        </section>
      ) : (
        <section>
          {products.map((p) => (
            <label key={p.id}>
              <span>{p.name}</span><span>{money(p.price_cents)}</span>
              <input type="number" min={0} max={99} value={qty[p.id] ?? 0} aria-label={`Quantity of ${p.name}`}
                onChange={(e) => setQty({ ...qty, [p.id]: Math.min(99, Math.max(0, Math.floor(Number(e.target.value) || 0))) })} />
            </label>
          ))}
          <button disabled={busy || !items.length} onClick={() => run(async () => setOrder(await api('/api/orders', {
            method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ items }) })))}>
            Place order for {money(total)}
          </button>
        </section>
      )}
    </main>
  );
}
createRoot(document.getElementById('root')!).render(<StrictMode><Store /></StrictMode>);
