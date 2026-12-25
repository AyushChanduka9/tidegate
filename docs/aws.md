# AWS deployment

**Status: written, formatted and validated with `make tf-check`. It has never been applied**, so nothing here is a measured result. Expect to fix something on the first apply.

## What it creates

| Part | Resource |
|---|---|
| Control plane | 2 Fargate tasks (0.25 vCPU, arm64) behind an internal network load balancer with TCP passthrough |
| State | RDS Postgres `db.t4g.micro` in one zone; S3 bucket for config blobs |
| Fleet | 3 `t4g.nano` servers in each of two regions, two proxy versions, agent and proxy under systemd |
| Metrics | Prometheus on one `t4g.micro` that finds the servers of both regions by tag |
| Network | One VPC per region, peered; private DNS name `control.tidegate.internal`; no NAT gateway |
| CI | GitHub Actions role through OIDC, limited to the main branch of one repository |
| Safety | Budget alarm at 50% spent and 100% forecast; every resource tagged `project=tidegate` |

Nothing accepts connections from the internet. The dashboard is reached through an SSM tunnel.

## Cost

Prices for `us-east-1` from the AWS price list on 25 December 2026. The second region costs a little more.

| Item | USD per hour |
|---|---|
| 2 Fargate tasks: 0.5 vCPU x 0.03238 + 1 GB x 0.00356 | 0.0198 |
| Network load balancer, with one capacity unit | 0.0285 |
| RDS `db.t4g.micro` | 0.0160 |
| 6 `t4g.nano` and 1 `t4g.micro` | 0.0336 |
| 9 public IPv4 addresses at 0.005 (that price is from memory, check it) | 0.0450 |
| **Total** | **about 0.14, or 3.40 per day** |

Disk, secrets, DNS zone, logs and traffic between regions are extra and small for a demo. The addresses cost more than any other line; a NAT gateway instead would cost more still.

## Steps

1. `cp deploy/terraform/example.tfvars deploy/terraform/terraform.tfvars` and set your e-mail address and repository.
2. `make aws-up`. Read the plan. This starts the bill.
3. `./scripts/aws-secrets.sh` creates the certificates and tokens. Terraform never sees them, so they are not in its state.
4. Set the four repository variables named in `.github/workflows/deploy.yml` from `terraform output`, then start that workflow. Tasks and servers wait until the image and the binaries exist.
5. `terraform -chdir=deploy/terraform output -raw tunnel` prints the command that opens the dashboard on `localhost:8080`.
6. `make aws-down` when finished. Then delete the parameters under `/tidegate/agents/`, which the script made.

## Different from the first plan

The plan had Auto Scaling groups. Each agent has a certificate for its own name, issued before it starts, and a scaling group picks its own names. That needs an enrolment service, which would check an instance identity document and sign a request. Fixed servers are the honest version without one.

`sslmode=require` encrypts the database connection but does not check the server's certificate. Production should ship the RDS CA bundle and use `verify-full`.
