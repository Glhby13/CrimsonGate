# syntax=docker/dockerfile:1
ARG GRAFANA_VERSION=13.3.2
FROM grafana/grafana:${GRAFANA_VERSION}

LABEL org.opencontainers.image.title="grafana-custom (CrimsonGate Oracle Datasource)" \
      org.opencontainers.image.description="Grafana with bundled CrimsonGate Oracle datasource plugin (crimsongate-datasource)"

# Copy into Grafana's bundled_plugins directory (/usr/share/grafana/data/plugins-bundled)
# rather than /var/lib/grafana/plugins so Kubernetes Helm emptyDir/PVC mounts on
# /var/lib/grafana do not shadow the pre-bundled plugin at runtime.
COPY --chown=472:0 dist/ /usr/share/grafana/data/plugins-bundled/crimsongate-datasource/

USER 472
