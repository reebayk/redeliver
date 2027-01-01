# Section 6 Evidence Index — Redeliver (Group 1)

- **Project:** Redeliver — E-Commerce Transaction Reliability Testing System
- **Course:** Developer Operations (CS-4404) · **Class/Section:** BSCS - Section BW
- **Repository:** `https://github.com/reebayk/redeliver` (Public, MIT License)
- **Baseline Commit:** `0a880f1` (PR #19 merged into `main`)

**Group 1 Members:**
1. Areeba Kalwar — `SP24-BSCS-0099`
2. Sakina Murtaza — `SP24-BSCS-0098`
3. Ammar Aamir — `SP24-BSCS-0081`
4. Huzaifa Akhlaq — `SP24-BSCS-0085`

## Evidence Mapping

| # | Professor Section 6 Requirement | Evidence Screenshot(s) | Source File / URL | Capture Notes & Honesty Statement |
|---|---|---|---|---|
| 1 | GitHub repository homepage showing name & URL | [`github-repo-homepage.png`](screenshots/github-repo-homepage.png) | `https://github.com/reebayk/redeliver` | Genuine headless Edge capture of the public repo homepage (`reebayk / redeliver`, Public, `main`, 19 branches, 20 commits, MIT license). |
| 2 | GitHub commit history showing multiple commits | [`github-commit-history.png`](screenshots/github-commit-history.png) | `https://github.com/reebayk/redeliver/commits/main/` | Genuine capture showing merged PR commits `#13`–`#19` on `main`, marked `Verified` with passing check badges. |
| 3 | Dockerfile opened in the actual repository | [`github-dockerfile.png`](screenshots/github-dockerfile.png) | [`apps/store/Dockerfile`](../../apps/store/Dockerfile) · `.../blob/main/apps/store/Dockerfile` | Genuine GitHub blob view showing the 3-stage `node:24-alpine` build and production stage copying built `store` and `web` artifacts. |
| 4 | Docker Compose config showing services & port mappings | [`github-docker-compose.png`](screenshots/github-docker-compose.png) | [`docker-compose.yml`](../../docker-compose.yml) · [`deploy/compose.demo.yml`](../../deploy/compose.demo.yml) | Genuine GitHub blob view of `docker-compose.yml` showing `db` (no host port, `pgdata`, `pg_isready` healthcheck) and `store` (`127.0.0.1:3000:3000`). |
| 5 | GitHub Actions workflow YAML showing jobs & steps | [`github-ci-workflow.png`](screenshots/github-ci-workflow.png) | [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) · `.../blob/main/.github/workflows/ci.yml` | Genuine GitHub blob view showing triggers (`pull_request`/`push` to `main`), `permissions: contents: read`, and `store` job configuration. |
| 6 | GitHub Actions run page showing successful execution | [`github-actions-run.png`](screenshots/github-actions-run.png), [`github-actions-runs.png`](screenshots/github-actions-runs.png), [`pr19-checks.png`](screenshots/pr19-checks.png) | `https://github.com/reebayk/redeliver/actions/runs/53178069348` · PR #19 | Genuine GitHub Actions run `#30` on `main` (`0a880f1`): `Success` (`1m 45s`) with all 5 green checkmarks (`Store 21s`, `Web 8s`, `Engine 56s`, `Docker image build 17s`, `Reliability 44s`), plus PR #19 expanded checks view. |
| 7 | Docker Compose terminal output showing healthy containers | [`docker-compose-healthy.png`](screenshots/docker-compose-healthy.png), [`docker-compose-ps.txt`](screenshots/docker-compose-ps.txt) | `docker compose -f deploy/compose.demo.yml ps` | Verbatim stdout captured from the running `redeliver-demo` stack showing all 4 containers `(healthy)` (`db-buggy`, `db-fixed`, `store-buggy` on `127.0.0.1:3000`, `store-fixed` on `127.0.0.1:3001`). `docker-compose-healthy.png` is a clean visual render of that exact saved stdout, not a desktop terminal window capture. |
| 8 | Storefront running in the browser | [`storefront-products.png`](screenshots/storefront-products.png) | `http://127.0.0.1:5173/` ([`apps/web/src/main.tsx`](../../apps/web/src/main.tsx)) | Genuine live browser capture showing the 3 seeded products (`Ceramic mug $12.00`, `Canvas tote $18.00`, `Notebook $7.00`), quantity inputs, and navigation links. |
| 9 | Successful paid checkout in the storefront | [`storefront-paid.png`](screenshots/storefront-paid.png) | `http://127.0.0.1:5173/` → `POST /api/orders/:id/pay` | Genuine live browser capture showing `Your order is paid`, `Total $12.00`, and order ID `ord_1b90cf8c-a31c-4ee8-abef-e7e41c7b3d36` via the Vite `/api` proxy to `store-buggy` (HTTP `200`). |
| 10 | `/demo` dashboard showing buggy vs fixed results | [`demo-comparison.png`](screenshots/demo-comparison.png), [`demo-comparison-full.png`](screenshots/demo-comparison-full.png) | `http://127.0.0.1:5173/demo` ([`apps/web/src/DemoDashboard.tsx`](../../apps/web/src/DemoDashboard.tsx)) | Genuine live browser capture after clicking **Run Comparison** (`seed 20`). In this capture, `BUGGY` failed 3 rules with **1 duplicate shipment** (timing-dependent; an earlier browser run and 10/10 CLI repeatability tests observed **2 duplicate shipments**), while `FIXED` passed all 4 rules with **0 duplicate shipments**. |
| 11 | Cloud deployment plan showing platform & steps | [`github-deployment-plan.png`](screenshots/github-deployment-plan.png) | [`docs/deployment-plan.md`](../deployment-plan.md) · `.../blob/main/docs/deployment-plan.md` | Genuine GitHub rendered preview of `docs/deployment-plan.md` documenting planned AWS `ap-south-1` `t3.micro` EC2, Caddy HTTPS, SSM access, `80`/`443` security group, cost protections, and zero-personal-spend status (**no AWS resources provisioned**). |

## Additional Submission Artifacts
- **Technical Report PDF (11 pages):** [`Redeliver-Report.pdf`](Redeliver-Report.pdf)
- **Presentation Deck (10 slides + speaker notes):** [`Redeliver-Presentation.pptx`](Redeliver-Presentation.pptx)
- **Task & Progress Tracking:** [`docs/tasks.md`](../tasks.md), [`docs/progress.md`](../progress.md)

## Security Check
- Zero credentials, `.env` values, tokens, API keys, AWS account IDs, or private keys appear in any screenshot or document.
- Local-only demo placeholder values (`local-only`, `local-only-secret`, `ci-only`) in repository YAML files are intentionally non-secret development defaults.

## Unavailable / Not Yet Completed Items
- **Live public AWS deployment URL:** Not provisioned due to the zero-personal-spend restriction (satisfied via [`docs/deployment-plan.md`](../deployment-plan.md)).
- **Desktop terminal window screenshot of `docker compose ps`:** `docker-compose-healthy.png` renders the verbatim live stdout saved in `docker-compose-ps.txt`; if your instructor prefers a raw OS PowerShell window capture, run `docker compose -f deploy/compose.demo.yml ps` and screenshot it manually.
- **Backup demo video (`T7.2`):** Not yet recorded (recommended before presenting).
- **Optional benchmark measurements (`T6.3`) and offline HTML timeline (`T6.1`):** Not yet completed and honestly left unchecked in `docs/tasks.md`.
