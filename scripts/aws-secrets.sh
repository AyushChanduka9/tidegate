#!/bin/bash
# Creates the certificates and tokens of the AWS deployment and stores them in
# Secrets Manager and Parameter Store. Run it once after "make aws-up".
# Needs: aws, terraform, openssl, and tg (go build ./cmd/tg) on the PATH.
set -euo pipefail
cd "$(dirname "$0")/.."
tf() { terraform -chdir=deploy/terraform output "$@"; }
region=$(tf -raw control_region)
dir=dev/aws-pki # ignored by git; holds the CA key, so keep it safe

tg pki init "$dir" --hosts control.tidegate.internal
put() { aws secretsmanager put-secret-value --region "$region" --secret-id "tidegate/$1" --secret-string "$2" >/dev/null; }
put ca "$(cat "$dir/ca.pem")"
put server-cert "$(cat "$dir/server.pem")"
put server-key "$(cat "$dir/server-key.pem")"
put signing-key "$(cat "$dir/signing-key.pem")"
if [ ! -f "$dir/tokens" ]; then
  (umask 077; echo "admin:approver:$(openssl rand -hex 24),ci:publisher:$(openssl rand -hex 24)" > "$dir/tokens")
fi
put tokens "$(cat "$dir/tokens")"

for server in $(tf -json servers | tr -d '[]",'); do
  tg pki agent "$dir" "$server"
  for f in ca.pem agent.pem agent-key.pem verify-key.pem; do
    aws ssm put-parameter --region "$region" --overwrite --type SecureString \
      --name "/tidegate/agents/$server/$f" --value "$(cat "$dir/agents/$server/$f")" >/dev/null
  done
done
echo "Done. API tokens are in $dir/tokens"
echo "Agent parameters are not managed by Terraform. After make aws-down, remove those under /tidegate/agents/."
