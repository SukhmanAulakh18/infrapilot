#!/usr/bin/env python3
"""Regenerate deploy/k8s/observability/prometheusrule.yaml from deploy/prometheus/alerts.yml."""
import os
root = os.path.join(os.path.dirname(__file__), "..")
alerts = open(os.path.join(root, "deploy/prometheus/alerts.yml")).read().splitlines(True)
i = next(k for k, l in enumerate(alerts) if l.startswith("groups:"))
head = "".join(alerts[:i])
rest = "".join(("  " + l if l.strip() else l) for l in alerts[i:])
open(os.path.join(root, "deploy/k8s/observability/prometheusrule.yaml"), "w").write(head + """# GENERATED from deploy/prometheus/alerts.yml (a test keeps them identical): edit that file and
# re-run: python3 scripts/gen-prometheusrule.py
apiVersion: monitoring.coreos.com/v1
kind: PrometheusRule
metadata:
  name: infrapilot
  namespace: infrapilot
  labels: {release: prometheus}
spec:
""" + rest)
