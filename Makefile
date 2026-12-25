# Needs Docker with Compose. Go and Node run in containers.
COMPOSE = docker compose -f deploy/compose/compose.yml
# Tests and measurements get their own database, apart from the demo.
TEST    = $(COMPOSE) -p tidegate-test
BENCH   = $(COMPOSE) -p tidegate-bench
SIM     = $(BENCH) run --rm --use-aliases bench
RECORD  = docker compose -f web/recorded/compose.yml
TF      = docker compose -f deploy/terraform/check.yml run --rm terraform

.PHONY: dev record video down test lint dst replays bench report proto tf-check aws-plan aws-up aws-down

dev: ## the whole system with a demo fleet; dashboard on http://localhost:8080
	$(COMPOSE) up -d --build
	@echo Dashboard: http://localhost:8080  token: local-demo-token-1

down:
	$(COMPOSE) down

record: ## plays every scenario on the running demo and saves it for the hosted demo
	$(RECORD) run --rm record

video: ## films the running demo into docs/demo.mp4
	$(RECORD) run --rm --build film

test: ## unit, property, crash and database tests with the race detector
	$(TEST) run --rm go go test -race ./...

lint:
	$(TEST) run --rm go go vet ./...

dst: ## 20,000 random rollout histories, and proof that planted bugs are found
	$(TEST) run --rm go go test ./sim/dst -v -count=1 -dst.seeds 20000

replays:
	$(BENCH) build bench
	$(SIM) replay all
	$(SIM) report

bench:
	$(BENCH) build bench
	$(SIM) false-alarms
	$(SIM) fanout
	$(SIM) failover
	$(SIM) faults
	$(SIM) stampede
	$(SIM) risk
	$(SIM) report

report: ## write bench/results into README.md
	$(SIM) report

proto: ## regenerate gen/ from proto/
	$(TEST) run --rm go sh scripts/proto.sh

tf-check: ## needs no AWS account
	$(TF) init -backend=false -input=false
	$(TF) fmt -check -recursive
	$(TF) validate

# These cost money. Read docs/aws.md before the first one.
aws-plan:
	cd deploy/terraform && terraform init && terraform plan -out=tidegate.plan
aws-up: aws-plan
	cd deploy/terraform && terraform apply tidegate.plan
aws-down:
	cd deploy/terraform && terraform destroy
