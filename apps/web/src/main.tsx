import { StrictMode, useEffect, useState, type MouseEvent } from 'react';
import { createRoot } from 'react-dom/client';
import { DemoDashboard } from './DemoDashboard';
import './style.css';

type Product = { id: number; name: string; price_cents: number };
type Order = { id: string; status: 'pending' | 'paid' | 'refunded'; total_cents: number };
const money = (cents: number) => `$${(cents / 100).toFixed(2)}`;

async function api<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, init);
  if (!res.ok) throw new Error(((await res.json().catch(() => ({}))) as { error?: string }).error ?? 'Request failed');
  return res.json() as Promise<T>;
}

function Store() {
  const [products, setProducts] = useState<Product[]>([]);
  const [qty, setQty] = useState<Record<number, number>>({});
  const [order, setOrder] = useState<Order>();
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const run = async (task: () => Promise<void>) => {
    setBusy(true);
    setError('');
    try {
      await task();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };

  useEffect(() => {
    void run(async () => setProducts(await api('/api/products')));
  }, []);

  const items = products.filter((p) => qty[p.id] > 0).map((p) => ({ productId: p.id, qty: qty[p.id] }));
  const total = products.reduce((sum, p) => sum + p.price_cents * (qty[p.id] ?? 0), 0);

  return (
    <div className="store-shell">
      <h1>Redeliver Store</h1>
      <p className="muted">A demo shop connected to the local store API. No real money moves.</p>
      {error && <p className="inline-alert" role="alert">{error}</p>}
      {order ? (
        <section className="store-card">
          <h2>Your order is {order.status}</h2>
          <p className="order-total">Total {money(order.total_cents)}</p>
          <p><code className="muted">{order.id}</code></p>
          <div className="store-actions">
            {order.status === 'pending' && (
              <button
                type="button"
                className="btn-primary"
                disabled={busy}
                onClick={() => void run(async () => setOrder(await api(`/api/orders/${order.id}/pay`, { method: 'POST' })))}
              >
                Pay now
              </button>
            )}
            <button type="button" className="btn-quiet" onClick={() => { setOrder(undefined); setQty({}); }}>
              Start a new order
            </button>
          </div>
        </section>
      ) : (
        <section className="store-card">
          <div className="product-list">
            {products.map((p) => (
              <label key={p.id} className="product-row">
                <span className="product-name">{p.name}</span>
                <span className="product-price">{money(p.price_cents)}</span>
                <input
                  type="number"
                  min={0}
                  max={99}
                  value={qty[p.id] ?? 0}
                  aria-label={`Quantity of ${p.name}`}
                  onChange={(e) =>
                    setQty({ ...qty, [p.id]: Math.min(99, Math.max(0, Math.floor(Number(e.target.value) || 0))) })
                  }
                />
              </label>
            ))}
          </div>
          <div className="store-actions">
            <button
              type="button"
              className="btn-primary"
              disabled={busy || !items.length}
              onClick={() =>
                void run(async () =>
                  setOrder(
                    await api('/api/orders', {
                      method: 'POST',
                      headers: { 'content-type': 'application/json' },
                      body: JSON.stringify({ items }),
                    }),
                  ),
                )
              }
            >
              Place order for {money(total)}
            </button>
          </div>
        </section>
      )}
    </div>
  );
}

function currentPath(): string {
  return window.location.pathname === '/demo' ? '/demo' : '/';
}

function App() {
  const [path, setPath] = useState<string>(currentPath);

  useEffect(() => {
    const onPop = () => setPath(currentPath());
    window.addEventListener('popstate', onPop);
    return () => window.removeEventListener('popstate', onPop);
  }, []);

  const navigate = (next: string) => (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
    e.preventDefault();
    if (window.location.pathname !== next) {
      window.history.pushState({}, '', next);
    }
    setPath(next);
  };

  return (
    <div className="app-frame">
      <nav className="top-nav" aria-label="Main navigation">
        <a href="/" className="brand" onClick={navigate('/')}>
          Redeliver
        </a>
        <div className="nav-links">
          <a href="/" className={path === '/' ? 'nav-link active' : 'nav-link'} onClick={navigate('/')}>
            Storefront
          </a>
          <a href="/demo" className={path === '/demo' ? 'nav-link active' : 'nav-link'} onClick={navigate('/demo')}>
            Redeliver Demo
          </a>
        </div>
      </nav>
      <main className={path === '/demo' ? 'main-wide' : 'main-narrow'}>
        {path === '/demo' ? <DemoDashboard /> : <Store />}
      </main>
    </div>
  );
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
