#!/usr/bin/env bash
set -euo pipefail

# Generates local, gitignored self-signed certificates and portable auto-login wallet
# for Oracle TCPS (port 2484) testing:
#   Host dir (${1:-testdata/oracle/tls/certs}, mode 0700):
#     - ca.pem / ca.key            : trusted test CA
#     - wrong-ca.pem / wrong-ca.key: untrusted CA for negative verification tests
#     - server.pem / server.key    : Oracle listener certificate (SANs: localhost, 127.0.0.1, oracle*)
#     - client.pem / client.key    : client certificate for mutual-TLS tests
#   Container stage dir (${2:-<parent>/wallet}, mode 0755, gitignored):
#     - ca.pem (0644) + cwallet.sso (0644) readable by non-root container UID (oracle 54321)
#       without exposing host private keys (*.key stay 0600 inside 0700 certs/) and without
#       ever placing server.p12 + .p12-pass in a world-traversable directory.

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
out_dir="${1:-${script_dir}/certs}"
wallet_stage_dir="${2:-$(dirname "${out_dir}")/wallet}"

# Never recursively clear an arbitrary caller-supplied staging directory.
if [[ "$(basename "${wallet_stage_dir}")" != "wallet" ]]; then
  echo "ERROR: wallet staging directory must end in /wallet" >&2
  exit 1
fi
mkdir -p "${out_dir}" "${wallet_stage_dir}"
chmod 700 "${out_dir}"
chmod 755 "${wallet_stage_dir}"

umask 077
tmp_work="$(mktemp -d "${TMPDIR:-/tmp}/cg-tls-work.XXXXXX")"
chmod 700 "${tmp_work}"
trap 'rm -rf "${tmp_work}" "${out_dir}/server.csr" "${out_dir}/client.csr" "${out_dir}/ca.srl"' EXIT

tmp_cfg="${tmp_work}/openssl.cnf"
cat > "${tmp_cfg}" <<'EOF'
[req]
distinguished_name = dn
prompt = no

[dn]
CN = CrimsonGate Test CA

[ca_ext]
basicConstraints = critical, CA:TRUE, pathlen:0
keyUsage = critical, keyCertSign, cRLSign
subjectKeyIdentifier = hash

[server_ext]
basicConstraints = CA:FALSE
keyUsage = critical, digitalSignature, keyEncipherment
extendedKeyUsage = serverAuth
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid,issuer
subjectAltName = DNS:localhost,DNS:oracle,DNS:oracle-free,DNS:oracle-tls,DNS:oracle-xe21,DNS:oracle-xe11,DNS:oracle-19c,IP:127.0.0.1

[client_ext]
basicConstraints = CA:FALSE
keyUsage = critical, digitalSignature, keyEncipherment
extendedKeyUsage = clientAuth
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid,issuer
EOF

openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
  -keyout "${out_dir}/ca.key" -out "${out_dir}/ca.pem" \
  -subj "/CN=CrimsonGate Test CA/O=CrimsonGate Dev" \
  -config "${tmp_cfg}" -extensions ca_ext 2>/dev/null

openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
  -keyout "${out_dir}/wrong-ca.key" -out "${out_dir}/wrong-ca.pem" \
  -subj "/CN=CrimsonGate Wrong Test CA/O=CrimsonGate Negative Test" \
  -config "${tmp_cfg}" -extensions ca_ext 2>/dev/null

openssl req -newkey rsa:2048 -nodes \
  -keyout "${out_dir}/server.key" -out "${out_dir}/server.csr" \
  -subj "/CN=localhost/O=CrimsonGate Dev" 2>/dev/null

openssl x509 -req -in "${out_dir}/server.csr" \
  -CA "${out_dir}/ca.pem" -CAkey "${out_dir}/ca.key" -CAcreateserial \
  -out "${out_dir}/server.pem" -days 365 \
  -extfile "${tmp_cfg}" -extensions server_ext 2>/dev/null

openssl req -newkey rsa:2048 -nodes \
  -keyout "${out_dir}/client.key" -out "${out_dir}/client.csr" \
  -subj "/CN=GRAFANA_RO/O=CrimsonGate Dev" 2>/dev/null

openssl x509 -req -in "${out_dir}/client.csr" \
  -CA "${out_dir}/ca.pem" -CAkey "${out_dir}/ca.key" -CAcreateserial \
  -out "${out_dir}/client.pem" -days 365 \
  -extfile "${tmp_cfg}" -extensions client_ext 2>/dev/null

chmod 600 "${out_dir}"/*.key
chmod 644 "${out_dir}"/*.pem

# Ephemeral PKCS#12 transport bundle stays 0600 inside 0700 tmp_work (never bind-mounted or copied publicly).
p12_pass_file="${tmp_work}/.p12-pass"
p12_file="${tmp_work}/server.p12"
openssl rand -hex 16 > "${p12_pass_file}"

p12_extra_flags=()
if openssl pkcs12 -help 2>&1 | grep -q -- '-legacy'; then
  p12_extra_flags+=(-legacy)
fi
openssl pkcs12 -export \
  "${p12_extra_flags[@]}" \
  -certpbe PBE-SHA1-3DES \
  -keypbe PBE-SHA1-3DES \
  -macalg sha1 \
  -inkey "${out_dir}/server.key" \
  -in "${out_dir}/server.pem" \
  -certfile "${out_dir}/ca.pem" \
  -name "oracle" \
  -passout "file:${p12_pass_file}" \
  -out "${p12_file}"
chmod 600 "${p12_pass_file}" "${p12_file}"

rm -f "${wallet_stage_dir}/ca.pem" "${wallet_stage_dir}/cwallet.sso" "${wallet_stage_dir}/server.p12" "${wallet_stage_dir}/.p12-pass"
cp -f "${out_dir}/ca.pem" "${wallet_stage_dir}/ca.pem"
chmod 644 "${wallet_stage_dir}/ca.pem"

orapki_image="${ORAPKI_IMAGE:-crimsongate/oracle-database:19.19.0-ee}"
built_wallet=0

if [[ "${CG_TLS_SKIP_WALLET:-0}" != "1" ]]; then
  if command -v orapki >/dev/null 2>&1 && orapki help >/dev/null 2>&1; then
    wtmp="${tmp_work}/wallet"
    mkdir -p "${wtmp}"
    chmod 700 "${wtmp}"
    orapki wallet create -wallet "${wtmp}" -auto_login_only >/dev/null
    orapki wallet add -wallet "${wtmp}" -trusted_cert -cert "${out_dir}/ca.pem" -auto_login_only >/dev/null
    tr -d '\r\n' < "${p12_pass_file}" | orapki wallet import_pkcs12 \
      -wallet "${wtmp}" -auto_login_only -pkcs12file "${p12_file}" >/dev/null
    cp -f "${wtmp}/cwallet.sso" "${wallet_stage_dir}/cwallet.sso"
    chmod 644 "${wallet_stage_dir}/cwallet.sso"
    built_wallet=1
  elif command -v docker >/dev/null 2>&1 && docker image inspect "${orapki_image}" >/dev/null 2>&1; then
    python3 -I - "${p12_pass_file}" "${out_dir}/ca.pem" "${p12_file}" <<'PY' \
      | docker run -i --rm --entrypoint bash "${orapki_image}" -lc '
        set -euo pipefail
        umask 077
        work="$(mktemp -d /tmp/cg-orapki.XXXXXX)"
        trap "rm -rf \"\${work}\"" EXIT
        IFS= read -r pass_b64
        IFS= read -r ca_b64
        IFS= read -r p12_b64
        printf "%s" "${pass_b64}" | base64 -d > "${work}/pass"
        printf "%s" "${ca_b64}"   | base64 -d > "${work}/ca.pem"
        printf "%s" "${p12_b64}"  | base64 -d > "${work}/server.p12"
        mkdir -p "${work}/w"
        orapki wallet create -wallet "${work}/w" -auto_login_only >/dev/null
        orapki wallet add -wallet "${work}/w" -trusted_cert -cert "${work}/ca.pem" -auto_login_only >/dev/null
        tr -d "\r\n" < "${work}/pass" | orapki wallet import_pkcs12 \
          -wallet "${work}/w" -auto_login_only -pkcs12file "${work}/server.p12" >/dev/null
        cat "${work}/w/cwallet.sso"
      ' > "${tmp_work}/cwallet.sso"
import base64, pathlib, sys
for arg in sys.argv[1:]:
    print(base64.b64encode(pathlib.Path(arg).read_bytes()).decode("ascii"))
PY
    if [[ ! -s "${tmp_work}/cwallet.sso" ]]; then
      echo "ERROR: Failed to build Oracle auto-login wallet cwallet.sso via ${orapki_image}" >&2
      exit 1
    fi
    cp -f "${tmp_work}/cwallet.sso" "${wallet_stage_dir}/cwallet.sso"
    chmod 644 "${wallet_stage_dir}/cwallet.sso"
    built_wallet=1
  else
    echo "ERROR: Cannot build auto-login wallet cwallet.sso (neither local 'orapki' nor Docker image '${orapki_image}' is available; set CG_TLS_SKIP_WALLET=1 for host-PEM-only generation)." >&2
    exit 1
  fi
fi

chmod 755 "${wallet_stage_dir}"
echo "Generated TCPS test certificates in ${out_dir} and container stage in ${wallet_stage_dir} (gitignored, wallet=${built_wallet})."
