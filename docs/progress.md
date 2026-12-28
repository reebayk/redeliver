# Progress

**Current phase:** 1 done; next is Phase 2 (Docker and CI)
**Next task:** T0.1 (create the GitHub repo), then T2.1
**Deadline:** not yet given
**Team (A-D):** not yet assigned

## Done
- Planning documents
- T1.1-T1.4: store API, buggy handler, fake provider, React pages

## Known issues / blocked
- Dockerfile and docker-compose.yml are drafted but NEVER RUN (verify in T2.1, T2.2)
- Store was tested on Node 22; recheck on Node 24
- /__test__/reset and /state are not built yet (needed before T4.2)
- Fixed handler not built (T3.3); only HANDLER_MODE=buggy works
- Weeks remaining and team size unconfirmed; plan assumes 6 weeks, 4 people

## Session log (newest first)
<!-- date | who | task | what changed | how verified | next -->
2026-12-28 | Areeba | T0.3 | instructor approved the Redeliver project name and e-commerce topic | confirmed by user | T2.1
2026-12-28 | Areeba | T0.2 | verified dev environment: Node.js v24.13.0, npm 11.6.2, Go go1.27.5 windows/amd64, Docker 29.10.2, Docker Compose v5.8.1 | `docker run hello-world` succeeded | T2.1
2026-12-28 | Claude | T1.1-T1.4 | store and web built | 7 tests pass, browser purchase on local PostgreSQL | T0.1, T2.1
