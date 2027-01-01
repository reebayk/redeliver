# Local Dual-Store Demo

Runs completely isolated **buggy** and **fixed** Redeliver store instances on localhost so `redeliver serve-demo` and the React storefront can demonstrate duplicate/out-of-order webhook failures alongside fixed transactional handling.

> **Local only:** `TEST_HOOKS=true` is enabled inside `deploy/compose.demo.yml` and both store ports bind strictly to `127.0.0.1`. Do **not** expose these services publicly. Production deployment (`deploy/compose.prod.yml`) keeps `TEST_HOOKS=false` and `HANDLER_MODE=fixed`.

## Port and Isolation Layout

| Service | Host Binding | Handler Mode | Database / Volume | Network |
|---|---|---|---|---|
| `store-buggy` | `127.0.0.1:3000` | `buggy` | `store_buggy` (`pgdata_buggy`) | `buggy_net` |
| `db-buggy` | *(none)* | — | `store_buggy` (`pgdata_buggy`) | `buggy_net` |
| `store-fixed` | `127.0.0.1:3001` | `fixed` | `store_fixed` (`pgdata_fixed`) | `fixed_net` |
| `db-fixed` | *(none)* | — | `store_fixed` (`pgdata_fixed`) | `fixed_net` |
| `redeliver serve-demo` | `127.0.0.1:8090` | — | Host process | Host |
| Effect sink (host) | `0.0.0.0:4400` | — | Idle no-op between runs; ephemeral recorder during runs | Reached via `host.docker.internal:4400` |

`store-buggy` uses `127.0.0.1:3000` so the existing Vite `/api` proxy in `apps/web/vite.config.ts` connects to it without modification. If the default `docker-compose.yml` stack is running, stop it first (`docker compose down` — without `-v`) to free port `3000`.

While no experiment is running, `redeliver serve-demo` keeps a stateless idle listener on `0.0.0.0:4400` so storefront **Pay now** notifications return HTTP `200` without storing any data. During an experiment, `serve-demo` pauses the idle listener, hands the port to `runner.RunPlan` to record real effects, and restores the idle listener afterward.

## Start the Dual-Store Environment

```sh
docker compose -f deploy/compose.demo.yml up --build -d
docker compose -f deploy/compose.demo.yml ps
```

Verify both health endpoints:

```sh
curl http://127.0.0.1:3000/health
curl http://127.0.0.1:3001/health
```

## Start the Demo API (`serve-demo`)

`WEBHOOK_SECRET` must match the secret passed to `deploy/compose.demo.yml` (defaults to `local-only-secret` for local demo use). Seed `20` is recommended for live demos: across 10 repeat runs each, `buggy` produced `duplicate_shipments=2` in 10/10 runs and `fixed` passed in 10/10 runs (`duplicate_shipments=0`).

**bash / sh:**
```sh
WEBHOOK_SECRET=local-only-secret go -C engine run ./cmd/redeliver serve-demo \
  --listen 127.0.0.1:8090 \
  --seed 20 \
  --buggy-config examples/demo-buggy.yaml \
  --fixed-config examples/demo-fixed.yaml
```

**PowerShell:**
```powershell
$env:WEBHOOK_SECRET = "local-only-secret"
go -C engine run ./cmd/redeliver serve-demo `
  --listen 127.0.0.1:8090 `
  --seed 20 `
  --buggy-config examples/demo-buggy.yaml `
  --fixed-config examples/demo-fixed.yaml
```

## Start the Web UI

With both stores and `serve-demo` running:

```sh
npm --prefix apps/web run dev
```

- Storefront (proxied to `store-buggy` via `/api`): `http://localhost:5173/`
- Redeliver Dashboard (API calls proxied to `serve-demo` via `/demo/health` and `/demo/run`): `http://localhost:5173/demo`

## Run Experiments

```sh
curl http://127.0.0.1:8090/demo/health
curl -X POST http://127.0.0.1:8090/demo/run -H "Content-Type: application/json" -d '{"preset":"buggy"}'
curl -X POST http://127.0.0.1:8090/demo/run -H "Content-Type: application/json" -d '{"preset":"fixed"}'
```

## Stop the Demo Environment

Preserve volumes when stopping:

```sh
docker compose -f deploy/compose.demo.yml down
```
