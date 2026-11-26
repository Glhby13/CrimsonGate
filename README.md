# Grafana data source plugin template

This template is a starting point for building a Data Source Plugin for Grafana.

## What are Grafana data source plugins?

Grafana supports a wide range of data sources, including Prometheus, MySQL, and even Datadog. There’s a good chance you can already visualize metrics from the systems you have set up. In some cases, though, you already have an in-house metrics solution that you’d like to add to your Grafana dashboards. Grafana Data Source Plugins enables integrating such solutions with Grafana.

## Getting started

### Backend

1. Update [Grafana plugin SDK for Go](https://grafana.com/developers/plugin-tools/key-concepts/backend-plugins/grafana-plugin-sdk-for-go) dependency to the latest minor version:

   ```bash
   go get -u github.com/grafana/grafana-plugin-sdk-go
   go mod tidy
   ```

2. Build plugin backend binaries for Linux, Windows and Darwin:

   ```bash
   mage -v
   ```

3. List all available Mage targets for additional commands:

   ```bash
   mage -l
   ```

### Frontend

1. Install dependencies

   ```bash
   npm install
   ```

2. Build plugin in development mode and run in watch mode

   ```bash
   npm run dev
   ```

3. Build plugin in production mode

   ```bash
   npm run build
   ```

4. Run the tests (using Jest)

   ```bash
   # Runs the tests and watches for changes, requires git init first
   npm run test

   # Exits after running all the tests
   npm run test:ci
   ```

5. Spin up a Grafana instance and run the plugin inside it (using Docker)

   ```bash
   npm run server
   ```

6. Run the E2E tests (using Playwright)

   ```bash
   # Spins up a Grafana instance first that we tests against
   npm run server

   # If you wish to start a certain Grafana version. If not specified will use latest by default
   GRAFANA_VERSION=11.3.0 npm run server

   # Starts the tests
   npm run e2e
   ```

7. Run the linter

   ```bash
   npm run lint

   # or

   npm run lint:fix
   ```

## Build image

> **Architecture note (Lab RAM optimization):** Container images are built directly on the Mac rather than via lab Jenkins (`sandbox-dev` is scaled to `0` to save cluster RAM on the 24 GB Mac host).

### Two-phase low-RAM flow (recommended on 24 GB Mac)

Running UTM VMs alongside Docker Desktop multi-arch `buildx` can exhaust Mac RAM/swap and stall VM storage (such as SeaweedFS S3 backing Harbor). Use the two-phase build window flow so unneeded VMs are gracefully stopped during compilation/packaging and started back for a lightweight `crane` push (without Docker Desktop running):

```bash
# 1. Gracefully shut down unneeded lab VMs (oracle-legacy, kube-worker-1, kube-controlplane, kafka, redis)
/Users/macbook/Documents/custom-apps/lab/scripts/lab-build-window.sh stop

# 2. Build frontend + backend and export multi-arch OCI tar (~/.cache/crimsongate/grafana-custom-<tag>.oci.tar)
#    Does not need Harbor (base/builder images may still be pulled from public registries unless cached).
#    Docker Desktop is stopped automatically at the end if this script started it.
./scripts/build-grafana-custom.sh build

# 3. Start push-phase VMs and wait until k8s nodes Ready, SeaweedFS S3 (:8333), and Harbor (/api/v2.0/ping = 200)
/Users/macbook/Documents/custom-apps/lab/scripts/lab-build-window.sh start

# 4. Push the OCI index tarball to Harbor via crane (no Docker needed) and verify both platform manifests
./scripts/build-grafana-custom.sh push

# 5. Roll out the updated image on the lab Grafana deployment
ssh lab-bastion "ssh kube-controlplane 'sudo /var/lib/rancher/rke2/bin/kubectl --kubeconfig /etc/rancher/rke2/rke2.yaml -n lab-dev rollout restart deploy/lab-grafana-dev-lab && sudo /var/lib/rancher/rke2/bin/kubectl --kubeconfig /etc/rancher/rke2/rke2.yaml -n lab-dev rollout status deploy/lab-grafana-dev-lab'"
```

### Single-step build + push (`all`, default)

When sufficient host memory is available and Harbor is already reachable:

```bash
./scripts/build-grafana-custom.sh          # equivalent to: ./scripts/build-grafana-custom.sh all
```

What the script does:
- Builds the production frontend bundle (`npm run build` via webpack) and `linux/amd64` + `linux/arm64` backend binaries (`mage -v build:linux build:linuxARM64`).
- Copies `dist/` into `/usr/share/grafana/data/plugins-bundled/crimsongate-datasource` owned by `uid 472` (`Dockerfile`), keeping the plugin intact when `/var/lib/grafana` is mounted as a Kubernetes `emptyDir` or `PersistentVolumeClaim`.
- In `build` mode: exports a multi-arch OCI image layout archive (`--output type=oci,dest=...`) outside git (`~/.cache/crimsongate/`), prints path + SHA-256, and stops Docker Desktop if the script launched it. This phase does not require Harbor access, though base/builder images may still be pulled from public registries unless already cached locally.
- In `push` mode: authenticates with `crane auth login --password-stdin` (reading the `grafana-custom+mac-push` robot secret from `lab/SECRETS.md` at runtime) using `SSL_CERT_FILE` with the lab CA (`certs/lab-wildcard.crt`), pushes with `crane push --index`, and verifies `linux/amd64` + `linux/arm64` digests via `crane manifest` / `crane digest`.
- In `all` mode: authenticates via `docker login --password-stdin` and builds + pushes `harbor.lab.local/grafana-custom/grafana-custom:13.3.2-crimsongate-0.1.0` directly via `docker buildx`.

Optional overrides: `REGISTRY`, `IMAGE_REPO`, `IMAGE_TAG`, `GRAFANA_VERSION`, `IMAGE_VERSION`, `PLATFORMS`, `DIST_IMAGE_DIR`, `OCI_TAR`, `HARBOR_ROBOT_USER`, `HARBOR_ROBOT_SECRET`, `LAB_CA_CERT`, `CRANE_BIN`, `SKIP_LOGIN=1`, `BUILDX_BUILDER`.

# Distributing your plugin

When distributing a Grafana plugin either within the community or privately the plugin must be signed so the Grafana application can verify its authenticity. This can be done with the `@grafana/sign-plugin` package.

_Note: It's not necessary to sign a plugin during development. The docker development environment that is scaffolded with `@grafana/create-plugin` caters for running the plugin without a signature._

## Initial steps

Before signing a plugin please read the Grafana [plugin publishing and signing criteria](https://grafana.com/legal/plugins/#plugin-publishing-and-signing-criteria) documentation carefully.

`@grafana/create-plugin` has added the necessary commands and workflows to make signing and distributing a plugin via the grafana plugins catalog as straightforward as possible.

Before signing a plugin for the first time please consult the Grafana [plugin signature levels](https://grafana.com/legal/plugins/#what-are-the-different-classifications-of-plugins) documentation to understand the differences between the types of signature level.

1. Create a [Grafana Cloud account](https://grafana.com/signup).
2. Make sure that the first part of the plugin ID matches the slug of your Grafana Cloud account.
   - _You can find the plugin ID in the `plugin.json` file inside your plugin directory. For example, if your account slug is `acmecorp`, you need to prefix the plugin ID with `acmecorp-`._
3. Create a Grafana Cloud API key with the `PluginPublisher` role.
4. Keep a record of this API key as it will be required for signing a plugin

## Signing a plugin

### Using Github actions release workflow

If the plugin is using the github actions supplied with `@grafana/create-plugin` signing a plugin is included out of the box. The [release workflow](./.github/workflows/release.yml) can prepare everything to make submitting your plugin to Grafana as easy as possible. Before being able to sign the plugin however a secret needs adding to the Github repository.

1. Please navigate to "settings > secrets > actions" within your repo to create secrets.
2. Click "New repository secret"
3. Name the secret "GRAFANA_API_KEY"
4. Paste your Grafana Cloud API key in the Secret field
5. Click "Add secret"

#### Push a version tag

To trigger the workflow we need to push a version tag to github. This can be achieved with the following steps:

1. Run `npm version <major|minor|patch>`
2. Run `git push origin main --follow-tags`

## Learn more

Below you can find source code for existing app plugins and other related documentation.

- [Basic data source plugin example](https://github.com/grafana/grafana-plugin-examples/tree/master/examples/datasource-basic#readme)
- [`plugin.json` documentation](https://grafana.com/developers/plugin-tools/reference/plugin-json)
- [How to sign a plugin?](https://grafana.com/developers/plugin-tools/publish-a-plugin/sign-a-plugin)
