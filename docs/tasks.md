# Tasks

Plan assumes 6 weeks and 4 people. Owners: A = store, B = DevOps, C = engine, D = web, report, docs.
With 3 people, split D's work. Replace letters with names.

Phases 0-3 secure the course marks. Do not start crash injection before Phase 3 is done.

## Phase 0: setup (week 1)
- [x] T0.1 (B) Public GitHub repo, these files, MIT license, branch protection, secret scanning. Done when: a direct push to main is rejected.
- [x] T0.2 (all) Install Node 24, Go, Docker; agree names for A-D. Done when: each runs `docker run hello-world`.
- [x] T0.3 (D) Send the proposal to the instructor; check the name "Redeliver" and the e-commerce topic are free. Done when: approval recorded in progress.md.

## Phase 1: store (week 1-2)
- [x] T1.1 (A) Fastify + TypeScript skeleton, /health, migrations, seed. Done when: health returns 200.
- [x] T1.2 (A) Products and orders API. Done when: tests show the server calculates totals.
- [x] T1.3 (A) Signature check, fake provider, buggy handler. Done when: bad signature gets 401; paying marks the order paid.
- [x] T1.4 (D) React pages: products, checkout, order status. Done when: a full purchase works in the browser.

## Phase 2: Docker and CI (week 2)
- [x] T2.1 (B) Multi-stage Dockerfile, non-root user. Done when: the image runs the store.
- [x] T2.2 (B) docker-compose.yml with store and postgres, healthchecks. Done when: `docker compose up --build` works on a clean clone.
- [x] T2.3 (B) Workflow: install, lint, test, build, image build. Done when: green on a PR. Take screenshots.

## Phase 3: AWS (week 3)
- [ ] T3.1 (B) Budget alert, EC2, security group, IAM role. Done when: only 80/443 are open.
- [ ] T3.2 (B) Push to GHCR and deploy with OIDC + SSM. Done when: a merge to main updates the live store.
- [ ] T3.3 (A) Fixed handler and outbox worker. Done when: unit tests cover duplicate and refund-first. Deploy it as the public store. (Code & tests verified; deployment pending T3.1/T3.2.)

## Phase 4: engine core (week 2-4, in parallel)
- [x] T4.1 (C) Config loader and event file. Done when: bad config exits 2 with a clear message.
- [x] T4.2 (C) Signed sender with retries, and the sink with idempotency keys. Done when: a clean run passes.
- [x] T4.3 (C) Seeded plan generator with duplicate, delay, drops. Done when: same seed gives identical JSON.
- [x] T4.4 (C) Three rule types and exit codes. Done when: buggy exits 1, fixed exits 0.
- [x] T4.5 (B) Add the reliability job to CI. Done when: both modes behave as expected on a PR.

## Phase 5: crash and shrink (week 4-5)
- [x] T5.1 (C) Crash before/after effect via docker compose. Done when: buggy ships twice, fixed does not.
- [x] T5.2 (C) ddmin shrinking and replay. Done when: a noisy failure shrinks and replays from failure.json.

## Phase 6: report and demo (week 5)
- [ ] T6.1 (D) Offline HTML timeline. Done when: a non-team member can explain the bug from it.
- [ ] T6.2 (C+D) serve-demo and the "Break it" page, with a separate demo-store. Done when: live, rate limited, rejects any input but the preset ID. (Local demo API, isolated dual-store Compose, and `/demo` dashboard verified & merged via PR #18/#19; public hosting pending T3.1/T3.2.)
- [ ] T6.3 (C) Measure targets; record real numbers. Done when: numbers are in README.

## Phase 7: submit (week 6)
- [ ] T7.1 (D) Report PDF, about 10 slides, screenshots.
- [ ] T7.2 (all) Demo video as backup if AWS or wifi fails.
- [ ] T7.3 (all) Viva rehearsal: everyone explains Git, Docker, CI/CD, idempotency.

## Stretch (only if all above is done)
Reusable GitHub Action with PR comment; Stripe-style signature preset.

## If time runs short, cut in this order
Stretch, live demo button (keep the report), crash "before" mode. Never cut Phases 1-3.
