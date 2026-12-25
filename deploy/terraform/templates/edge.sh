#!/bin/bash
# Installs the demo proxy and the agent on one server.
set -euo pipefail

useradd --system --home-dir /var/lib/tidegate --create-home tidegate
install -d -o tidegate -g tidegate -m 0700 /etc/tidegate
until aws s3 cp --region ${param_region} s3://${artifacts}/latest/linux-arm64/ /usr/local/bin/ --recursive \
  && [ -s /usr/local/bin/tidegate-agent ] && [ -s /usr/local/bin/tidegate-sim ]; do
  sleep 15 # CI has not uploaded the binaries yet
done
chmod 0755 /usr/local/bin/tidegate-agent /usr/local/bin/tidegate-sim
for f in ca.pem agent.pem agent-key.pem verify-key.pem; do
  until aws ssm get-parameter --region ${param_region} --with-decryption --name /tidegate/agents/${instance}/$f \
    --query Parameter.Value --output text > /etc/tidegate/$f; do sleep 15; done
done
chown tidegate:tidegate /etc/tidegate/*
chmod 0400 /etc/tidegate/*

cat > /etc/systemd/system/edge-proxy.service <<'UNIT'
[Unit]
Description=Demo edge proxy
[Service]
User=tidegate
ExecStart=/usr/local/bin/tidegate-sim serve --instance ${instance} --app bot-features --software ${proxy_version} --root /var/lib/tidegate/config --self-load 50
Restart=always
RestartSec=1
[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/tidegate-agent.service <<'UNIT'
[Unit]
Description=Tidegate agent
After=network-online.target
Wants=network-online.target
[Service]
User=tidegate
ExecStart=/usr/local/bin/tidegate-agent --instance ${instance} --dir /var/lib/tidegate/config --servers https://control.tidegate.internal:7443 --label role=edge --label region=${region} --label proxy_version=${proxy_version} --health-url http://127.0.0.1:9101/healthz --reload-url http://127.0.0.1:9101/tidegate/reload
Restart=always
RestartSec=1
[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable --now edge-proxy tidegate-agent
