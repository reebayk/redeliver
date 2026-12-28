# Design

## Stack
| Part | Choice |
|---|---|
| Engine | Go (latest stable, pinned in go.mod), standard library + a YAML parser |
| Store API | Node 24 LTS, TypeScript, Fastify, `pg` |
| Frontend | React + Vite, built to static files served by the store |
| Database | PostgreSQL 17 |
| Local/CI | Docker Compose, GitHub Actions |
| Cloud | AWS: one EC2 instance, Caddy for HTTPS, images on GHCR |

## Repository layout
    apps/store/      API, webhook handlers, outbox worker, migrations, Dockerfile
    apps/web/        React app
    engine/cmd/redeliver/
    engine/internal/ config plan provider sink crash rules shrink report demo
    examples/        redeliver.yaml, events.jsonl
    deploy/          compose.prod.yml, Caddyfile, deploy.sh
    .github/workflows/
    docker-compose.yml

## How a run works
    engine (runs on the host)                 Docker Compose
    reset state  ------------------------->   store  <-->  postgres
    send signed webhooks with faults ----->   store
    sink :4400   <-------------------------   store side effects
    docker compose kill / start  ---------->  store
    read final state, check rules, report

The store container reaches the host sink via `extra_hosts: host.docker.internal:host-gateway`. The engine runs on the host so no container needs the Docker socket.

## Database
- products(id, name, price_cents)
- orders(id, status: pending|paid|refunded, total_cents, created_at)
- order_items(order_id, product_id, qty)
- processed_events(event_id PK, received_at)
- outbox(id, order_id, kind, status: pending|sent|cancelled, UNIQUE(order_id, kind))

## HTTP API (store)
- GET  /api/products
- POST /api/orders            {items:[{productId, qty}]}
- GET  /api/orders/:id
- POST /api/orders/:id/pay    fake provider signs and sends the webhook
- POST /webhooks/payments
- GET  /health
- POST /__test__/reset , GET /__test__/state   (only if TEST_HOOKS=true)

## Webhook contract
    {"id":"evt_1","type":"payment.succeeded","data":{"order_id":"ord_1","amount_cents":4999}}
Types: `payment.succeeded`, `payment.refunded` (full refunds only).
Headers: `X-Timestamp` (unix seconds), `X-Signature: sha256=HMAC(secret, timestamp + "." + rawBody)`.
Verify against the RAW body with a constant-time compare. Reject if older than 5 minutes. Each attempt is re-signed.

## Buggy handler (deliberate)
1. SELECT processed_events (check-then-act).
2. Call shipment and receipt effects directly, no idempotency key.
3. Set status to paid unconditionally.
4. Insert processed_events.

Expected failures: concurrent duplicates ship twice; crash after shipping ships again on retry; refund arriving first is overwritten by paid.

## Fixed handler
One transaction:
1. INSERT processed_events ON CONFLICT DO NOTHING; if nothing inserted, return 200.
2. SELECT the order FOR UPDATE.
3. succeeded: pending -> paid, add outbox rows. If already refunded, do nothing.
4. refunded: pending or paid -> refunded, cancel unsent outbox rows.
5. Commit, return 200.

An outbox worker (FOR UPDATE SKIP LOCKED) sends each effect with `Idempotency-Key: order_id:kind`, then marks it sent.

**Key point:** a crash between "send" and "mark sent" causes a resend. The receiver must deduplicate by idempotency key. The sink counts one key once, as a well-designed downstream service would.

## Sink
POST /effects/{shipment|receipt_email} with {order_id}. Records time, body, key.

## Plan and faults
A plan = clean in-order delivery + a list of perturbations:
- duplicate(event, concurrent)
- delay(event, ms)                      causes reordering
- drop_request(event, attempt)
- drop_response(event, attempt)         app processes, provider never hears
- crash(effect, order, before|after)    before = effect not recorded; after = recorded; kill before replying

Provider retries up to 5 attempts with compressed backoff (50 ms base). The final attempt never has an injected fault, so a correct app can always succeed. At most one crash per run by default. After a kill: start, wait for /health, continue.
After the last delivery, wait for 300 ms with no new effects before checking rules.

## Determinism limit
Plans are reproducible from a seed. Races inside the app are not. Reports show how often a failure reproduced (for example 3/3 or 1/3).

## Shrinking
Delta debugging (ddmin) over the perturbation list. A candidate "fails" if the SAME rule breaks in at least 1 of 3 runs. Save the result as failure.json.

## Config (examples/redeliver.yaml)
    target: http://localhost:3000/webhooks/payments
    secret_env: WEBHOOK_SECRET
    reset: http://localhost:3000/__test__/reset
    state: http://localhost:3000/__test__/state
    health: http://localhost:3000/health
    sink: 0.0.0.0:4400
    crash_service: store
    events: events.jsonl
    rules:
      - {type: at_most_once, effect: shipment, key: order_id}
      - {type: at_most_once, effect: receipt_email, key: order_id}
      - {type: exactly_once, effect: shipment, key: order_id, only: [ord_1]}
      - {type: final_state, path: orders.ord_2.status, equals: refunded}

Fixtures: ord_1 is paid. ord_2 is paid, then refunded.

## CLI
    redeliver run -c redeliver.yaml --runs 100 --seed 1 --report report.html
    redeliver replay -c redeliver.yaml --file failure.json
    redeliver serve-demo

## CI/CD (GitHub Actions)
1. store: npm ci, lint, typecheck, test, build
2. engine: go vet, go test, go build
3. docker: build images
4. reliability: fixed mode must exit 0; buggy mode must exit 1 (this tests the tester)
5. on main only: push images to GHCR, deploy to AWS

Deploy uses GitHub OIDC to assume an IAM role, then AWS SSM Run Command. No long-lived AWS keys stored. Never deploy from pull requests.

## AWS
- Region ap-south-1 (changeable). One x86 EC2 instance, start at t3.micro; add swap or move to t3.small if memory is short.
- Compose services: caddy, store (public, fixed), demo-store, postgres (two databases).
- Open ports 80 and 443 only. No port 22, 4400 or 5432 to the internet.
- `serve-demo` runs on the host as a systemd service, reachable only through Caddy. It accepts only a preset ID (buggy or fixed), runs one job at a time with rate limiting.
- HTTPS needs a domain name.

## Cost warning
New accounts get $100 in credits and can earn up to $100 more. The Free plan ends after 6 months or when credits run out, and a payment card is required. Existing or previous AWS account holders are not eligible. Public IPv4 addresses and running instances use credits. Set a budget alert on day one. Get the instructor's approval before enabling anything paid.
Check current terms: https://aws.amazon.com/free/
