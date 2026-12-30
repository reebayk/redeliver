# AWS Deployment Plan (T3.1)

**Status:** Planning document only. **No AWS resources have been provisioned.**

This document records the planned AWS deployment architecture, security controls, and cost protections for Redeliver. It aligns with [design.md](design.md) and satisfies the course deployment-plan option in [requirements.md](requirements.md) while AWS provisioning is deferred.

---

## 1. Architecture

- **AWS region:** `ap-south-1` (Mumbai; changeable before provisioning)
- **Compute:** One `x86_64` EC2 instance
- **Planned instance type:** `t3.micro` initially (1 GiB RAM; provisional and subject to memory validation with swap or upgrade to `t3.small` only if needed and eligible)
- **Runtime:** Docker Compose running on the host:
  - `caddy` — reverse proxy terminating HTTPS (ports `80`/`443`)
  - `store` — public store running with `HANDLER_MODE=fixed` and `TEST_HOOKS=false`
  - `demo-store` — isolated demo store (only when `T6.2` is implemented)
  - `postgres` — PostgreSQL 17 container (separate databases for public store and demo store)
- **Host demo service (planned in `T6.2`):** `serve-demo` as a `systemd` service reachable only through Caddy (accepts preset ID only, rate limited)
- **Remote access:** AWS Systems Manager (SSM Session Manager / Run Command) only. **No SSH port, no SSH key pair.**
- **Metadata security:** Require IMDSv2 (`HttpTokens: required`).
- **Image delivery (planned in `T3.2`):** Container images published to GitHub Container Registry (GHCR) and pulled by the host during deploy.

```mermaid
flowchart LR
  User["Internet User"] -->|"TCP 80 / 443"| SG["Security Group (80/443 only)"]
  SG --> Caddy["Caddy (HTTPS)"]
  Caddy --> Store["store (HANDLER_MODE=fixed, TEST_HOOKS=false)"]
  Caddy --> Demo["serve-demo (preset ID only, T6.2)"]
  Store --> PG["PostgreSQL 17 (Docker)"]
  Demo --> DemoStore["demo-store (isolated DB, T6.2)"]
  DemoStore --> PG
  GHA["GitHub Actions (main only, OIDC)"] -->|"SSM Run Command"| EC2["EC2 Instance (IAM SSM Role)"]
```

---

## 2. Security Group

### Inbound Rules
| Protocol | Port | Source | Purpose |
|---|---|---|---|
| TCP | `80` | `0.0.0.0/0` (and `::/0` if IPv6 enabled) | Public HTTP (redirect to HTTPS / ACME challenge) |
| TCP | `443` | `0.0.0.0/0` (and `::/0` if IPv6 enabled) | Public HTTPS |

Explicitly **blocked / no inbound rules** for:
- TCP `22` (SSH)
- TCP `3000` (store API direct access)
- TCP `4400` (test sink)
- TCP `5432` (PostgreSQL)

### Outbound Rules
Outbound traffic is documented separately from inbound rules:
- Initial baseline: allow outbound TCP `443` (HTTPS to GHCR, AWS SSM endpoints, Let's Encrypt ACME, OS security updates), TCP `80` (OS package mirrors if needed), and UDP/TCP `53` (DNS).
- If AWS default allow-all outbound is used during initial bootstrap, review and tighten it to the minimum required destinations/ports afterward.

---

## 3. IAM

- **EC2 instance role:** Dedicated role attached via an instance profile with minimum permissions required for AWS Systems Manager (`AmazonSSMManagedInstanceCore`). No administrator permissions and no unrelated service access.
- **GitHub Actions deploy role (planned in `T3.2`):** Separate least-privilege role assumed via GitHub OIDC (`https://token.actions.githubusercontent.com`), trust policy scoped strictly to `main` (never pull requests), permitting only `ssm:SendCommand` (for `AWS-RunShellScript` on the target instance) and command invocation reads.
- **Credentials rule:** **No long-lived AWS access keys** stored in GitHub Secrets, the repository, or the EC2 instance. Never commit AWS account IDs, role ARNs, `.env` files, or secrets.

---

## 4. Storage

- **Root volume:** Encrypted EBS volume (default AWS-managed KMS key; `gp3` planned).
- **Proposed size:** `20 GB` (**provisional** — final size must be verified against Free Plan limits, Docker image footprint, and PostgreSQL disk usage before provisioning).
- **Backups / snapshots:** Do not leave unused EBS snapshots behind after demonstration, as snapshots continue to consume storage credits/costs.

---

## 5. Budget and Cost Protection

- **Create budget alert first:** Set up an AWS Budgets monthly alert **before** launching any billable resource (monitoring gross usage before credits with email notifications at 50%, 80%, and 100% actual and forecasted spend).
- **Track all credit-consuming items:**
  - Free Plan credits and **credit expiration date**
  - EC2 instance runtime (`t3.micro` / `t3.small`)
  - EBS root volume and snapshots (billed **even when EC2 is stopped**)
  - Public IPv4 address (billed per hour while allocated)
  - Data transfer out beyond free allowance
- **Avoid paid add-ons:** No RDS, no Application Load Balancer, no NAT Gateway, no unattached Elastic IPs, no paid domain purchases (unless covered by a free/student benefit).
- **End-of-demo cleanup:** **Terminate** the EC2 instance and delete unused EBS volumes/snapshots after verification and demonstration so charges do not continue after stopping.
- **Plan lock:** **Never upgrade** the AWS Free Plan to a Paid Plan.

---

## 6. Intended Deployment Procedure

> **Prerequisite:** `T3.2` deployment configuration (`deploy/compose.prod.yml`, `deploy/Caddyfile`, `deploy/deploy.sh`, and GHCR + OIDC/SSM deploy workflow) must exist and pass review before provisioning and deploying.

1. Confirm zero-personal-spend eligibility, remaining Free Plan credits, expiry date, and instructor approval.
2. Create the AWS Budget alert (before any billable resource).
3. Create the EC2 SSM IAM role and the security group allowing **only** inbound TCP `80` and `443`.
4. Provision one `x86_64` EC2 instance in `ap-south-1` with no SSH key pair, encrypted provisional EBS volume, IMDSv2 required, the SSM role, and the `80`/`443` security group.
5. Verify the instance appears **Online** in AWS Systems Manager and confirm inbound rules show only `80` and `443` open.
6. Bootstrap Docker and Docker Compose on the host via SSM Session Manager (and configure swap if `t3.micro` memory is tight).
7. Configure production environment secrets directly on the host (never committed to Git): `HANDLER_MODE=fixed`, `TEST_HOOKS=false`, strong random `WEBHOOK_SECRET` and database password.
8. Point the chosen domain name's DNS `A` record to the instance's public IPv4 address.
9. Run the `T3.2` deployment workflow (GHCR push + OIDC + SSM Run Command) to deploy `caddy`, `store`, and `postgres` using `deploy/compose.prod.yml`.
10. Verify HTTP → HTTPS redirect, valid TLS certificate from Caddy, `GET /health` returning `200`, normal purchase flow, and that ports `22`, `3000`, `4400`, and `5432` are unreachable from the public internet.
11. Capture screenshots for course submission; terminate EC2 and delete unused storage afterward.

---

## 7. Current Limitations

- No domain name has been selected (required for Caddy automatic HTTPS).
- Exact AMI (e.g., Ubuntu Server 24.04 LTS vs. Amazon Linux 2023) and EBS volume size are not finalized.
- Combined memory usage (`caddy` + `store` + `demo-store` + `postgres` + `serve-demo`) has not been measured on a 1 GiB `t3.micro`.
- Instructor approval for AWS usage has not been confirmed.
- Current AWS Free Plan eligibility, exact remaining credits, and expiration date must be verified live in the AWS Billing Console before launching anything.
- `deploy/` files and the GHCR/OIDC/SSM deploy workflow (`T3.2`) are not created yet.

---

## 8. Financial Restriction

- The project owner **cannot spend personal money** on cloud hosting.
- **No AWS resources have been provisioned**, and no billing or IAM settings have been modified.
- Previously observed Free Plan credits are **not** permission to spend.
- Actual AWS provisioning and deployment are strictly conditional on:
  1. Verified zero-personal-spend Free Plan eligibility (without upgrading the account),
  2. Current credit balance and expiry verification, and
  3. Explicit approval from the owner and instructor before creating any billable resource.
- If live deployment is unavailable or risks out-of-pocket charges, this document serves as the course **deployment-plan** alternative noted in [requirements.md](requirements.md).
