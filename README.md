# Redeliver (working name)

**Buy once. Get shipped three times. Find that bug before your customers do.**

Payment providers can send the same event twice, late, or again after a failure. Redeliver plays the provider against a real app, injects those faults (including killing the app mid-request), checks business rules, and shrinks any failure to the few steps that cause it.

Status: Phase 1 (store) done. See [progress](docs/progress.md).

## Run it
    docker compose up --build
Then open http://localhost:3000. The payment handler is deliberately buggy for now.

Tests (needs a throwaway PostgreSQL database):

    cd apps/store && npm ci
    TEST_DATABASE_URL=postgres://user:pass@localhost:5432/testdb npm test

## Documents
| File | Answers |
|---|---|
| [requirements](docs/requirements.md) | What are we building? |
| [design](docs/design.md) | How does it work? |
| [tasks](docs/tasks.md) | What do we do, in what order? |
| [progress](docs/progress.md) | Where are we now? |
| [decisions](docs/decisions.md) | Why did we choose this? |

Course project for CS-4404 Developer Operations.
