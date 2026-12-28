# Rules for every AI tool and every team member

## Project
Redeliver: an e-commerce store plus a test engine that proves whether the store's payment webhook handling survives duplicate, delayed, lost and concurrent events and process crashes.

## Start of every session
1. Read `docs/progress.md` (where we are).
2. Read the next task in `docs/tasks.md`.
3. Read the parts of `docs/requirements.md` and `docs/design.md` that the task touches.
4. State your plan in a few lines before writing code.

## While working
- Do ONE task at a time. Do not start the next one unasked.
- Follow `docs/design.md`. If it is wrong or unclear, stop, propose a change, and record it in `docs/decisions.md` once a human agrees.
- Do not add features outside `docs/requirements.md`.
- Prefer the standard library. A new dependency needs a one-line reason in `docs/decisions.md`.
- Never claim something works without running it. Say what you ran and what it printed.

## End of every session
1. Check the task's "Done when" line.
2. Tick it in `docs/tasks.md` only if it passes.
3. Update `docs/progress.md`: done, next, known issues.
4. Explain the change in simple words so the owner can defend it in the viva.

## Code standards
- Store: TypeScript strict mode, parameterized SQL only, tests with Vitest.
- Engine: Go, `gofmt`, `go vet`, table tests, errors returned and wrapped.
- Money is integer cents. Times are UTC.

## Git
- Never push straight to `main`. Branch as `feat/T1.2-orders`, open a PR, one teammate reviews, CI must pass.
- Small commits: `feat(store): add order API (T1.2)`.

## Safety (this repo is PUBLIC)
- Never commit secrets, `.env` files, AWS keys or account IDs you want private.
- Test hooks (`/__test__/*`) exist only when `TEST_HOOKS=true`, never on the public store.
- The public demo must never accept a URL, command or config from a visitor.

## Commands (keep this current)
- Start: `docker compose up --build`
- Store tests: `cd apps/store && npm test`
- Engine tests: `cd engine && go test ./...`
- Reliability run: `redeliver run -c redeliver.yaml --runs 100`
