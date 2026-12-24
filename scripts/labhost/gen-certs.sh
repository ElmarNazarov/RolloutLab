#!/usr/bin/env bash
# Generate the mutual-TLS material of a dedicated lab host (Master §17.3, docs/guides/lab-host.md):
# a lab CA, the Docker Engine's server certificate and the RolloutLab worker's client certificate.
# Local openssl only; nothing is sent anywhere.
#
#   scripts/labhost/gen-certs.sh OUT_DIR [SAN ...]
#
# SANs name the engine as the worker dials it; "labhost" is always included (the worker's
# extra_hosts name), add the host's DNS name and addresses, e.g.:
#   scripts/labhost/gen-certs.sh ./labhost-tls DNS:lab1.internal IP:10.0.0.20
#
# Output (keys 0600):
#   OUT_DIR/ca.pem ca-key.pem                 lab CA (keep ca-key.pem offline after issuing)
#   OUT_DIR/server/{ca,server-cert,server-key}.pem   for dockerd --tlsverify on the lab host
#   OUT_DIR/client/{ca,cert,key}.pem          for the worker (DOCKER_CERT_PATH layout)
# DAYS (default 365) sets the validity; rotate by re-running and replacing both sides.
set -euo pipefail

out="${1:?usage: gen-certs.sh OUT_DIR [SAN ...]}"
shift
days="${DAYS:-365}"
command -v openssl >/dev/null || { echo "gen-certs: openssl is required" >&2; exit 2; }
if [ -e "$out/ca-key.pem" ]; then
  echo "gen-certs: $out already holds a CA; remove it or choose another directory" >&2
  exit 2
fi
umask 077
mkdir -p "$out/server" "$out/client"

sans="DNS:labhost"
for s in "$@"; do
  case "$s" in
    DNS:*|IP:*) sans="$sans,$s" ;;
    *) echo "gen-certs: SAN '$s' must start with DNS: or IP:" >&2; exit 2 ;;
  esac
done

openssl ecparam -name prime256v1 -genkey -noout -out "$out/ca-key.pem"
openssl req -new -x509 -sha256 -days "$days" -key "$out/ca-key.pem" -subj "/CN=RolloutLab lab CA" \
  -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" -out "$out/ca.pem"

leaf() { # name cn ext-file
  openssl ecparam -name prime256v1 -genkey -noout -out "$out/$1-key.pem"
  openssl req -new -sha256 -key "$out/$1-key.pem" -subj "/CN=$2" -out "$out/$1.csr"
  openssl x509 -req -sha256 -days "$days" -in "$out/$1.csr" -CA "$out/ca.pem" -CAkey "$out/ca-key.pem" \
    -CAcreateserial -extfile "$3" -out "$out/$1-cert.pem"
  rm -f "$out/$1.csr"
}
ext="$(mktemp)"
trap 'rm -f "$ext"' EXIT
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=serverAuth\nsubjectAltName=%s\n' "$sans" > "$ext"
leaf server labhost "$ext"
printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=clientAuth\n' > "$ext"
leaf client rolloutlab-worker "$ext"

cp "$out/ca.pem" "$out/server/ca.pem"
mv "$out/server-cert.pem" "$out/server/server-cert.pem"
mv "$out/server-key.pem" "$out/server/server-key.pem"
cp "$out/ca.pem" "$out/client/ca.pem"
mv "$out/client-cert.pem" "$out/client/cert.pem"
mv "$out/client-key.pem" "$out/client/key.pem"
rm -f "$out/ca.srl"
chmod 644 "$out/ca.pem" "$out/server/ca.pem" "$out/client/ca.pem" "$out/server/server-cert.pem" "$out/client/cert.pem"

openssl verify -CAfile "$out/ca.pem" "$out/server/server-cert.pem" "$out/client/cert.pem"
echo "server SANs: $sans"
echo "copy $out/server/* to /etc/docker/tls/ on the lab host and $out/client/* to deploy/compose/secrets/labhost/ next to the worker"
