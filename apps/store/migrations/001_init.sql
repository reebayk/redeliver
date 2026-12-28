CREATE TABLE IF NOT EXISTS products (id SERIAL PRIMARY KEY, name TEXT UNIQUE NOT NULL, price_cents INT NOT NULL CHECK (price_cents > 0));
CREATE TABLE IF NOT EXISTS orders (id TEXT PRIMARY KEY, status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','paid','refunded')),
  total_cents INT NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS order_items (order_id TEXT REFERENCES orders(id) ON DELETE CASCADE, product_id INT REFERENCES products(id), qty INT NOT NULL CHECK (qty > 0));
CREATE TABLE IF NOT EXISTS processed_events (event_id TEXT PRIMARY KEY, received_at TIMESTAMPTZ NOT NULL DEFAULT now());
CREATE TABLE IF NOT EXISTS outbox (id SERIAL PRIMARY KEY, order_id TEXT NOT NULL, kind TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','cancelled')), UNIQUE (order_id, kind));
INSERT INTO products (name, price_cents) VALUES ('Ceramic mug', 1200), ('Canvas tote', 1800), ('Notebook', 700) ON CONFLICT (name) DO NOTHING;
