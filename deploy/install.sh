#!/usr/bin/env bash
# Installe / met à jour vps-monitor sur le VPS. Idempotent. À lancer en root
# depuis le dossier qui contient le binaire `vps-monitor` et le dossier `deploy/`.
#   sudo ./deploy/install.sh
set -euo pipefail

SRC="$(cd "$(dirname "$0")/.." && pwd)"
SVC_USER=vps-monitor
PORT_HTTPS="${PORT_HTTPS:-443}"

[[ $EUID -eq 0 ]] || { echo "à lancer en root (sudo)" >&2; exit 1; }
[[ -x "$SRC/vps-monitor" ]] || { echo "binaire introuvable: $SRC/vps-monitor" >&2; exit 1; }
cd /tmp

echo "==> Utilisateur système ${SVC_USER}"
if ! id "$SVC_USER" &>/dev/null; then
  useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin "$SVC_USER"
fi
for g in systemd-journal adm; do
  if getent group "$g" >/dev/null; then usermod -aG "$g" "$SVC_USER"; fi
done

echo "==> Binaire"
install -m 0755 -o root -g root "$SRC/vps-monitor" /usr/local/bin/vps-monitor.new
mv -f /usr/local/bin/vps-monitor.new /usr/local/bin/vps-monitor

echo "==> Configuration"
install -d -m 0750 -o root -g "$SVC_USER" /etc/vps-monitor
install -d -m 0700 -o root -g root /etc/credstore
if [[ ! -f /etc/vps-monitor/config.env ]]; then
  # deploy/config.env (non versionné) si fourni, sinon le modèle
  CFG_SRC="$SRC/deploy/config.env"
  [[ -f "$CFG_SRC" ]] || CFG_SRC="$SRC/deploy/config.env.example"
  install -m 0640 -o root -g "$SVC_USER" "$CFG_SRC" /etc/vps-monitor/config.env
  echo "   config créée : /etc/vps-monitor/config.env (renseigne CF_API_TOKEN, CF_ZONE_ID, ALLOWED_TAILSCALE_USERS)"
else
  echo "   config existante conservée"
fi
# shellcheck disable=SC1091
LISTEN="$(. /etc/vps-monitor/config.env; echo "${LISTEN_ADDR:-127.0.0.1:9100}")"
# shellcheck disable=SC1091
CF_CFG="$(. /etc/vps-monitor/config.env; echo "${CLOUDFLARED_CONFIG:-/etc/cloudflared/config.yml}")"

echo "==> Unité systemd"
install -m 0644 "$SRC/deploy/vps-monitor.service" /etc/systemd/system/vps-monitor.service
systemctl daemon-reload
systemctl enable vps-monitor.service >/dev/null
systemctl restart vps-monitor.service

if ! runuser -u "$SVC_USER" -- test -r "$CF_CFG"; then
  echo "!! ${CF_CFG} illisible par ${SVC_USER} : les sites ne seront pas découverts."
  echo "   Ce fichier ne contient pas de secret (le credential du tunnel est le .json à part) :"
  echo "   chmod 644 ${CF_CFG}   (ou déclare les sites via SITES= dans config.env)"
fi

echo "==> Publication sur le tailnet (tailscale serve, HTTPS)"
tailscale serve --bg --https="$PORT_HTTPS" "http://${LISTEN}"

echo "==> Vérification"
code=000
for _ in $(seq 1 10); do
  code="$(curl -s -o /dev/null -w '%{http_code}' "http://${LISTEN}/api/me" || true)"
  [[ "$code" != 000 ]] && break
  sleep 1
done
if [[ "$code" != 403 && "$code" != 200 ]]; then
  echo "!! le service ne répond pas (HTTP ${code}) — journalctl -u vps-monitor -n 50" >&2
  exit 1
fi
echo "   service OK (HTTP ${code} sans identité Tailscale : attendu 403)"
DNS="$(tailscale status --json | sed -n 's/^ *"DNSName": *"\([^"]*\)\.",*$/\1/p' | head -1)"
SUFFIX=""
[[ "$PORT_HTTPS" == 443 ]] || SUFFIX=":$PORT_HTTPS"
echo
echo "OK — https://${DNS}${SUFFIX}/"
echo "(l ACL Tailscale doit autoriser tag:vps:${PORT_HTTPS}, cf. README)"
