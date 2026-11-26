# Changelog

## 1.0.0 (Unreleased)

- Visual builder: a picked table with no column yet now queries `SELECT *` instead of sending empty SQL (which silently showed "No data"). Image `0.2.1`.
- Image build v2 (grafana-custom `0.2.0`): `build-grafana-custom.sh [mode] <grafana-version> [plugin[@version] ...]` bundles official catalog plugins for offline servers (`scripts/resolve-plugins.py`: compatibility check against `grafanaDependency`, SHA-256 verification, `plugins.lock`; default list `plugins/default.txt`). Fix `push`: no more nested OCI index (`crane push` without `--index`) and platform entries must be plain image manifests.
- Initial release of the CrimsonGate Oracle Database datasource plugin (`crimsongate-datasource`) for Grafana 13.3+.
- Add multi-arch (`linux/amd64`, `linux/arm64`) custom Grafana `13.3.2` image build (`Dockerfile`, `.dockerignore`, and `scripts/build-grafana-custom.sh`) bundling `crimsongate-datasource` under `/usr/share/grafana/data/plugins-bundled`.
