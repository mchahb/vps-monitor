#!/usr/bin/env bash
# Mise en place UNE FOIS (en root) du déploiement CI de vps-monitor. Idempotent.
#   sudo bash bootstrap-ci.sh <ci_monitor.pub> [Owner/Repo]
#
# Crée :
#   - l'utilisateur app-monitor (convention app-* : le SIEM traite ses
#     sessions comme de l'automatisation) dans ssh-users ;
#   - sa clé CI en forced-command (restrict), authorized_keys appartenant à ROOT :
#     l'utilisateur ne peut pas modifier sa propre commande forcée ;
#   - /usr/local/sbin/vps-monitor-deploy (ancre de confiance, vérifie cosign) ;
#   - une règle sudoers limitée à ce script, SANS argument.
set -euo pipefail

PUBKEY_FILE="$(realpath "${1:?usage: bootstrap-ci.sh <ci_monitor.pub> [Owner/Repo]}")"
GH_REPO="${2:-mchahb/vps-monitor}"
SRC="$(cd "$(dirname "$0")" && pwd)"
U=app-monitor
DEPLOY=/usr/local/sbin/vps-monitor-deploy
SUDOERS=/etc/sudoers.d/vps-monitor-deploy
cd /tmp

[[ $EUID -eq 0 ]] || { echo "à lancer en root (sudo)" >&2; exit 1; }
[[ "$GH_REPO" =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] || { echo "Owner/Repo invalide : $GH_REPO" >&2; exit 1; }
command -v cosign >/dev/null || { echo "cosign absent" >&2; exit 1; }
[[ -x /usr/local/bin/vps-monitor ]] || { echo "vps-monitor non installé : lancer d'abord deploy/install.sh" >&2; exit 1; }
ssh-keygen -lf "$PUBKEY_FILE" >/dev/null || { echo "clé publique invalide : $PUBKEY_FILE" >&2; exit 1; }
PUBKEY="$(head -1 "$PUBKEY_FILE")"
[[ "$PUBKEY" =~ ^ssh-ed25519\ [A-Za-z0-9+/=]+( .*)?$ ]] || { echo "clé ed25519 attendue" >&2; exit 1; }

echo "==> Utilisateur ${U}"
id "$U" &>/dev/null || useradd --create-home --shell /bin/sh "$U"
passwd -l "$U" >/dev/null
usermod -aG ssh-users "$U"
chmod 0750 "/home/$U"

echo "==> Clé CI (forced-command, authorized_keys root)"
install -d -m 0755 -o root -g root "/home/$U/.ssh"
printf 'restrict,command="sudo -n %s" %s\n' "$DEPLOY" "$PUBKEY" > "/home/$U/.ssh/authorized_keys"
chown root:root "/home/$U/.ssh/authorized_keys"
chmod 0644 "/home/$U/.ssh/authorized_keys"

echo "==> Script de déploiement (identité attendue : ${GH_REPO}, branche main)"
sed "s|__GH_REPO__|${GH_REPO}|" "$SRC/vps-monitor-deploy" > "${DEPLOY}.new"
bash -n "${DEPLOY}.new"
install -m 0755 -o root -g root "${DEPLOY}.new" "$DEPLOY"
rm -f "${DEPLOY}.new"

echo "==> sudoers (ce script uniquement, sans argument)"
printf '%s ALL=(root) NOPASSWD: %s ""\n' "$U" "$DEPLOY" > "${SUDOERS}.new"
visudo -cf "${SUDOERS}.new" >/dev/null
install -m 0440 -o root -g root "${SUDOERS}.new" "$SUDOERS"
rm -f "${SUDOERS}.new"

echo "==> Vérifications"
runuser -u "$U" -- sudo -n -l "$DEPLOY" >/dev/null && echo "   sudo limité à ${DEPLOY} : OK"
if runuser -u "$U" -- sudo -n "$DEPLOY" x </dev/null >/dev/null 2>&1; then
  echo "!! sudo accepte des arguments : règle trop large" >&2; exit 1
fi
echo "   arguments refusés : OK"
if echo "pas une archive" | runuser -u "$U" -- sudo -n "$DEPLOY" >/dev/null 2>&1; then
  echo "!! le script a accepté une archive invalide" >&2; exit 1
fi
echo "   archive invalide refusée : OK"

TS_IP="$(tailscale ip -4 | head -1)"
SSH_PORT="$(awk '/^Port /{print $2}' /etc/ssh/sshd_config.d/*.conf 2>/dev/null | tail -1)"
SSH_PORT="${SSH_PORT:-22}"
echo
echo "Secrets GitHub à créer dans ${GH_REPO} :"
echo "  VPS_HOST        = ${TS_IP}"
echo "  VPS_SSH_PORT    = ${SSH_PORT}"
echo "  VPS_KNOWN_HOSTS = (ligne ci-dessous)"
ssh-keyscan -p "$SSH_PORT" -t ed25519 "$TS_IP" 2>/dev/null
echo "  VPS_SSH_KEY     = clé PRIVÉE correspondant à $(basename "$PUBKEY_FILE")"
echo "  TS_OAUTH_CLIENT_ID / TS_OAUTH_SECRET = client OAuth Tailscale (tag:ci)"
