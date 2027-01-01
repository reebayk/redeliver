# Progress

**Current phase:** 2 done; next is Phase 3 (AWS)
**Next task:** T3.1 (Budget alert, EC2, security group, IAM role)
**Deadline:** not yet given
**Team (A-D):** not yet assigned

## Done
- Planning documents
- T1.1-T1.4: store API, buggy handler, fake provider, React pages
- T2.1: multi-stage Dockerfile verified (non-root `node`, runs against PostgreSQL 17)
- T2.2: docker-compose.yml verified with persistent volume `redeliver_pgdata` and healthchecks on both services
- T2.3: GitHub Actions CI workflow verified green on PR #5 (merge commit `8436035`)
- T4.1: Go engine config loader, strict `yaml.v3` validation, JSONL event loader, CLI `redeliver run -c <path>` (exit `0` / `2`), and example fixtures (engine execution continues in T4.2–T4.4)

## In progress / partial
- T3.1 (planning only): AWS deployment plan documented in `docs/deployment-plan.md`; AWS provisioning deferred due to zero-personal-spend restriction and pending verification/approval
- T3.3 (code & tests only): fixed handler, outbox worker, and `HANDLER_MODE=fixed` verified (17/17 tests); public deployment pending T3.1/T3.2

## Known issues / blocked
- T3.1 AWS provisioning deferred: zero-personal-spend restriction; no AWS resources created; Free Plan eligibility/credits/expiry, domain, AMI, EBS size, memory sizing, and instructor approval pending (see `docs/deployment-plan.md`)
- /__test__/reset and /state are not built yet (needed before T4.2)
- T3.3 public store deployment pending (blocked on T3.1/T3.2); `HANDLER_MODE=fixed` is implemented and tested, default remains `buggy`
- Outbox worker (`fixed.ts`) processes oldest pending row first without retry backoff (head-of-line blocking on persistent send failure; Go sink for `Idempotency-Key` deduplication not built until Phase 4)
- Weeks remaining and team size unconfirmed; plan assumes 6 weeks, 4 people

## Session log (newest first)
<!-- date | who | task | what changed | how verified | next -->
2026-12-30 | Areeba | T4.1 | implemented Go engine config loader (`engine/internal/config`) with strict `gopkg.in/yaml.v3` (`KnownFields(true)`) validation, JSONL event loader (relative path resolved from config directory, original event JSON bytes and ordering preserved), CLI command `redeliver run -c <path>` (exit `0` for valid setup, `2` for setup/configuration errors), and example fixtures (`examples/redeliver.yaml`, `examples/events.jsonl`); Decision #12 recorded | `gofmt -l engine` clean, `go -C engine vet ./...` passed, `go -C engine test ./...` passed (unit + CLI tests), `go -C engine build ./...` passed; `-race` not run locally because CGO is unavailable on Windows (planned for Linux CI in T4.5) | T4.2
2026-12-30 | Areeba | T3.1 (plan only) | created `docs/deployment-plan.md` documenting architecture, security group (`80`/`443` only), IAM SSM role, provisional encrypted EBS, cost protections, deployment sequence, limitations, and zero-personal-spend restriction; AWS provisioning deferred | documentation-only review (`git diff --check`); no AWS resources created and `T3.1` kept unchecked | T3.2 / T4.1 (or T3.1 provisioning once eligible & approved)
2026-12-30 | Areeba | T3.3 (partial) | added `fixed.ts` (transactional handler + `FOR UPDATE SKIP LOCKED` outbox worker sending `Idempotency-Key`), wired `HANDLER_MODE=fixed` (default `buggy`), added `test/fixed.test.ts`, set `--no-file-parallelism` in `apps/store/package.json` (`buggy.ts`, deps, migrations unchanged) | `typecheck` passed, `build` passed, 17/17 Vitest tests passed against fresh PostgreSQL 17 (incl. concurrent duplicate, refund-first, concurrent pay/refund race, cancel, retry with mock idempotent sink, signed HTTP refund) | T3.1 (public deployment pending T3.1/T3.2)
2026-12-28 | Areeba | T2.3 | GitHub Actions CI workflow created (`.github/workflows/ci.yml`); strict `tsc --noEmit` recorded as Decision #11 | PR #5 merged (`8436035`); backend typecheck, all 7 tests, and build passed; frontend typecheck and build passed; Docker image build passed (reported by user) | T3.1
2026-12-28 | Areeba | T2.2 | added persistent PostgreSQL named volume (`redeliver_pgdata`), improved PostgreSQL healthcheck (`-d store`, `timeout: 3s`), and added Node-based store healthcheck in `docker-compose.yml` | `docker compose config` passed; `docker compose up --build -d` succeeded; both services reached `healthy`; `GET /health`, `GET /`, and `GET /api/products` returned HTTP 200; PostgreSQL marker survived `docker compose down` and `docker compose up -d`; temporary test table removed and volume preserved | T2.3
2026-12-28 | Areeba | T2.1 | built existing multi-stage Dockerfile (`redeliver-store:test`, 66.7 MB content size) with no code changes | runtime tested against PostgreSQL 17 as non-root `node`; `GET /health`, `GET /`, and `GET /api/products` returned HTTP 200; temporary containers and network cleaned up | T2.2
2026-12-28 | Areeba | T0.3 | instructor approved the Redeliver project name and e-commerce topic | confirmed by user | T2.1
2026-12-28 | Areeba | T0.2 | verified dev environment: Node.js v24.13.0, npm 11.6.2, Go go1.27.5 windows/amd64, Docker 29.10.2, Docker Compose v5.8.1 | `docker run hello-world` succeeded | T2.1
2026-12-28 | Claude | T1.1-T1.4 | store and web built | 7 tests pass, browser purchase on local PostgreSQL | T0.1, T2.1
