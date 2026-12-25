#!/bin/bash
set -euo pipefail
dnf install -y docker
systemctl enable --now docker
mkdir -p /etc/prometheus
cat > /etc/prometheus/prometheus.yml <<'CONFIG'
global:
  scrape_interval: 5s
  scrape_timeout: 4s
scrape_configs:
  - job_name: apps
    honor_labels: true
    ec2_sd_configs:
%{ for r in regions ~}
      - region: ${r}
        port: 9100
        filters: [{name: "tag-key", values: ["tidegate-instance"]}, {name: "instance-state-name", values: ["running"]}]
%{ endfor ~}
    relabel_configs:
      - source_labels: [__meta_ec2_tag_tidegate_instance]
        target_label: tg_instance
CONFIG
docker run -d --name prometheus --restart unless-stopped -p 9090:9090 \
  -v /etc/prometheus/prometheus.yml:/etc/prometheus/prometheus.yml:ro prom/prometheus:v3.17.0
