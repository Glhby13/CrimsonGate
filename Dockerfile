# syntax=docker/dockerfile:1
ARG GRAFANA_VERSION=13.3.2
FROM grafana/grafana:${GRAFANA_VERSION}

ARG TARGETARCH
ARG IMAGE_VERSION=dev
LABEL org.opencontainers.image.title="grafana-custom (CrimsonGate Oracle Datasource)" \
      org.opencontainers.image.description="Grafana with the bundled CrimsonGate Oracle datasource and catalog plugins for offline use" \
      org.opencontainers.image.version="${IMAGE_VERSION}"

# Everything goes into Grafana's bundled plugin directory
# (/usr/share/grafana/data/plugins-bundled) rather than /var/lib/grafana/plugins,
# so Helm emptyDir/PVC mounts on /var/lib/grafana cannot shadow it and the
# server never needs internet access to install plugins.
USER root
COPY build/plugins/ /tmp/catalog-plugins/
COPY scripts/install-bundled-plugins.sh /tmp/install-bundled-plugins.sh
RUN sh /tmp/install-bundled-plugins.sh "${TARGETARCH}" \
 && rm -rf /tmp/catalog-plugins /tmp/install-bundled-plugins.sh
COPY build/plugins/plugins.lock /usr/share/grafana/BUNDLED_PLUGINS.lock
COPY --chown=472:0 dist/ /usr/share/grafana/data/plugins-bundled/crimsongate-datasource/

USER 472
