# Changelog

## 1.0.0 (Unreleased)

- Initial release of the CrimsonGate Oracle Database datasource plugin (`crimsongate-datasource`) for Grafana 13.3+.
- Add multi-arch (`linux/amd64`, `linux/arm64`) custom Grafana `13.3.2` image build (`Dockerfile`, `.dockerignore`, and `scripts/build-grafana-custom.sh`) bundling `crimsongate-datasource` under `/usr/share/grafana/data/plugins-bundled`.
