# Requirements

## Problem
Webhook handlers are usually tested with one event, once, in order. Real delivery includes retries, duplicates, reordering and crashes, which can ship an order twice or undo a refund.

## Users
- Developers who receive payment webhooks (tool users)
- Shoppers (demo store)
- Instructor and recruiters (evaluate the demo)

## Features: store
| ID | Requirement | Accepted when |
|---|---|---|
| S1 | List products | Page shows seeded products and prices |
| S2 | Checkout | Choosing items creates a `pending` order with a server-calculated total |
| S3 | Pay | "Pay" makes the fake provider send a signed webhook |
| S4 | Order status | Page shows `pending`, `paid` or `refunded` |
| S5 | Two handler modes | `buggy` and `fixed` chosen by `HANDLER_MODE` |

No login, cart persistence or admin panel.

## Features: engine
| ID | Requirement | Accepted when |
|---|---|---|
| E1 | Signed delivery | Store accepts valid signatures and rejects invalid or old ones |
| E2 | Faults: duplicate (incl. concurrent), delay/reorder, lost request, lost response | Each can be produced on its own in a test |
| E3 | Crash injection | App is SIGKILLed just before or after a chosen side effect, then restarted |
| E4 | Seeded plans | Same events + profile + seed gives an identical plan |
| E5 | Rules: at_most_once, exactly_once, final_state | Each has a passing and a failing test |
| E6 | Shrinking (must-have) | Removing any one remaining fault stops the failure from reproducing in the retries made |
| E7 | Replay | A saved `failure.json` can be run again |
| E8 | Reports | Terminal, JSON and a single offline HTML timeline |
| E9 | Config file | Another app can be tested using `redeliver.yaml` without engine changes |
| E10 | CI gate | Exit 0 pass, 1 rule broken, 2 setup error or inconclusive |
| E11 | Public demo | Visitor picks `buggy` or `fixed`, runs a preset, sees the timeline |

An app under test must send side effects to the sink, expose reset, state and health URLs, and (for crash tests) run as a Docker Compose service.

## Targets (measure and publish; not yet proven)
- Engine binary under 20 MB
- Engine memory under 50 MB
- 100 non-crash schedules on the sample store in under 60 s
- Each crash schedule under 5 s
- Fixed store: 0 violations over 200 seeds. Buggy store: every planted bug found.

## Out of scope
SaaS accounts, billing, real payments, real customer data, non-HTTP queues, Kubernetes.

## Course requirements checklist
- [ ] 2-3 working features (S1-S4)
- [ ] GitHub repo with history and at least two merged branches
- [ ] Dockerfile and docker-compose.yml
- [ ] GitHub Actions: dependencies, build, test, Docker image build
- [ ] AWS deployment URL, or a deployment plan
- [ ] Screenshots: running container, successful workflow
- [ ] PDF report and about 10 slides
- [ ] 10-15 minute presentation; every member can explain Git, Docker, CI/CD
