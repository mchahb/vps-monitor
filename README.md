# VPS Monitor

Tableau de bord de supervision pour un serveur Linux (stack type : Cloudflare Tunnel · Tailscale · Podman rootless),
**accessible uniquement depuis le tailnet**. Un seul binaire Go statique (~8 Mo, ~20 Mo de RAM),
sans dépendance, interface embarquée.

| Onglet | Contenu | Source |
|---|---|---|
| Vue d'ensemble | **KPI** (état global, sites en ligne, disponibilité 1 h, visites 24 h, connexions), **alertes actives**, CPU détaillé (user/sys/iowait/**steal**), mémoire (applis/cache/swap), disque (+ inodes), **I/O disque**, réseau, charge, **pression PSI**, courbes 1 h, services, **top processus** (rattachés à leur site/unité), infos système, interfaces | `/proc`, `/sys/block`, `/proc/pressure`, `statfs`, `systemctl show` |
| Sites | par site : état, **disponibilité 1 h** (barre minute par minute), latence p50/p95, connexions, CPU (en % et en cœurs), RAM / limite / pic, **OOM kills**, **redémarrages détectés**, démarré depuis, PSI du conteneur, visites 24 h et 5xx (Cloudflare) ; courbes connexions / latence / CPU / RAM par site | ingress cloudflared, `/proc/net/tcp`, cgroups v2, health checks |
| Visiteurs | visites, uniques (hier vs moyenne 7 j), pages vues, 4xx/5xx, cache, bande passante, menaces, uniques/jour 30 j, comparatif par domaine, et par domaine : pays, pages, **référents, appareils, navigateurs**, codes HTTP, heure de pointe | API GraphQL Analytics Cloudflare |
| Logs | par site (service seul ou tout `app-SLUG`), par service système, noyau ; KPI erreurs/avertissements/débit ; filtre et **flux en direct** | `journalctl -o json` |
| Connexions | états TCP, connexions entrantes par port, sessions SSH, appareils du tailnet, ports en écoute (avec rôle), destinations sortantes | `/proc/net/tcp`, `who`, `tailscale status` |

### Exports

| Quoi | Où | Formats |
|---|---|---|
| **Logs** sur une période (15 min → 30 j, ou dates précises), avec la source, le niveau et le filtre de l'onglet | onglet Logs → *Exporter les logs* ; « Logs 24 h ↓ » sur chaque carte de site | texte `.log`, CSV (tableur), NDJSON |
| **Métriques** de la dernière heure (système + chaque site/worker) | Vue d'ensemble → *Métriques 1 h (CSV)* | CSV |
| **Rapport complet** (état, alertes, services, processus, historique) — à joindre à un incident | Vue d'ensemble → *Rapport complet (JSON)* | JSON |

Garde-fous : mêmes contrôles d'accès que le reste, 100 000 lignes et 31 jours max, 2 min max,
sources en liste blanche, noms de fichiers assainis, **cellules CSV neutralisées** (`=`, `+`, `-`, `@`
préfixés d'une apostrophe : un message de log piégé ne s'exécute pas comme formule dans un tableur).

### Alertes calculées

Recalculées à chaque échantillon (5 s), avec l'heure de première détection : site arrêté · health check en échec ·
disponibilité < 99 % · OOM kill · RAM d'un site > 85 % de sa limite · redémarrage d'un site · disque ≥ 85 / 95 % ·
inodes ≥ 85 % · RAM disponible < 10 / 5 % · swap > 50 % · steal ≥ 10 % · PSI mémoire / CPU / I/O · descripteurs de
fichiers · service en échec ou arrêté · redémarrage requis (unattended-upgrades) · 5xx ≥ 5 % à l'edge Cloudflare.

Consommation mesurée : **~0,4 % d'un cœur et ~18 Mo de RAM** (en scannant ~420 processus toutes les 5 s).

## Pourquoi cette architecture

- **Pas de conteneur** : un conteneur rootless ne voit ni `/proc` de l'hôte, ni le journal, ni les cgroups des autres
  utilisateurs. Le moniteur tourne donc en service systemd natif, sous un utilisateur système **sans aucun privilège**
  (seulement le groupe `systemd-journal`), avec un durcissement systemd strict (lecture seule, aucune capacité,
  128 Mo max).
- **Visiteurs = Cloudflare** : sans reverse proxy local, le trafic arrive par le tunnel directement dans les
  conteneurs. Il n'existe donc aucun access log local : la seule source fiable est l'edge Cloudflare.
- **Découverte automatique des sites** : `config.yml` de cloudflared donne `domaine → port`. Le propriétaire du socket
  en écoute sur ce port (pasta, lancé par `app-SLUG`) donne le slug, donc l'UID, donc le cgroup
  `user@UID.service/app.slice/SLUG.service` et les logs. Un nouveau site provisionné
  apparaît tout seul.
- **« Connexions actives »** = connexions TCP établies entre cloudflared et le conteneur. cloudflared garde un pool de
  connexions keep-alive : c'est un indicateur de charge concurrente, pas un nombre de visiteurs (pour ça, voir
  l'onglet Visiteurs).

## Accès : tailnet uniquement

```
Ton laptop ──WireGuard──▶ tailscale serve (:443 HTTPS, cert *.ts.net) ──▶ 127.0.0.1:9100 (vps-monitor)
                           └ ajoute Tailscale-User-Login
```

1. Le binaire n'écoute **que sur `127.0.0.1`** : rien n'est exposé, même sans UFW.
2. `tailscale serve` le publie sur le tailnet en HTTPS et injecte l'identité (`Tailscale-User-Login`) du pair
   authentifié.
3. Le moniteur **refuse toute requête sans cette identité** (403), et filtre par `ALLOWED_TAILSCALE_USERS` si
   renseigné. Les nœuds taggés (`tag:ci`) n'ont pas d'identité utilisateur, donc pas d'accès.

### Prérequis Tailscale (admin console, une fois)

**DNS** → activer *MagicDNS* et *HTTPS Certificates*.

**Access Controls** → ajouter le port 443 à la règle admin existante :

```jsonc
{ "action": "accept", "src": ["autogroup:admin"], "dst": ["tag:vps:22,443"] },
```

La CI (`tag:ci`) reste limitée à `tag:vps:22`.

## Installation et déploiement

Chaîne de confiance : **build en CI, signature cosign keyless,
vérification côté VPS avant toute installation, health-gate + rollback**.

```
git push main ─▶ GitHub Actions : gofmt/vet/tests → govulncheck → build statique → tar
                 → cosign sign-blob (keyless, OIDC du workflow) ─(tailnet, tag:ci)─▶
app-monitor@VPS (forced-command) ─▶ sudo -n vps-monitor-deploy
    vérifie l'archive (contenu exact) → cosign verify-blob (identité = ce workflow sur main)
    → installe binaire + unité → restart → /healthz doit répondre la NOUVELLE version
    → sinon rollback automatique vers la version précédente
```

- `deploy/ci/vps-monitor-deploy` est **l'ancre de confiance** : installé une fois en root, il
  n'est jamais livré par la CI (elle ne peut donc pas assouplir sa propre vérification).
- `app-monitor` ne peut exécuter **que** ce script, sans argument (`sudoers`), via une clé en
  `restrict,command=…` dont le `authorized_keys` appartient à root.
- Testé en environnement isolé : archive invalide, fichier en trop, traversée `../`, signature
  invalide → rejet sans rien toucher ; binaire qui ne démarre pas → rollback.

### Première installation (une fois)

1. **Tailscale** (admin console) : *DNS → HTTPS Certificates* activé ; ACL :
   ```jsonc
   { "action": "accept", "src": ["autogroup:admin"], "dst": ["tag:vps:22,443"] },
   { "action": "accept", "src": ["tag:ci"],          "dst": ["tag:vps:22"] }
   ```
   (vérifier que `tag:ci` n'a **pas** 443 : la CI ne doit pas lire le dashboard).
2. **Service** : `make deploy-manual` (copie + `sudo deploy/install.sh`) — crée l'utilisateur
   `vps-monitor`, l'unité durcie, `/etc/vps-monitor/config.env`, `tailscale serve --https=443`.
3. **CI** : générer la clé `ssh-keygen -t ed25519 -N '' -C gha-vps-monitor -f ci_monitor`, puis
   sur le VPS `sudo bash deploy/ci/bootstrap-ci.sh ci_monitor.pub <owner>/vps-monitor` ; il
   affiche les secrets GitHub à créer (`VPS_HOST`, `VPS_SSH_PORT`, `VPS_KNOWN_HOSTS`) ; y ajouter
   `VPS_SSH_KEY` (clé privée, puis **supprimer la copie locale**) et `TS_OAUTH_CLIENT_ID/SECRET`.

Ensuite : **`git push` sur `main`** = déploiement. `make deploy-manual` reste la procédure de secours.

### Configuration (`/etc/vps-monitor/config.env`, conservée entre déploiements)

- **`ALLOWED_TAILSCALE_USERS`** : ton login Tailscale.
- **`CF_ZONE_ID`** : page *Overview* de la zone Cloudflare.
- **Token Cloudflare** (*Zone · Analytics · Read*, lecture seule) : **pas** dans `config.env` mais en
  credential systemd, jamais exposé dans l'environnement du processus :
  ```bash
  sudo install -m 600 /dev/stdin /etc/credstore/vps-monitor.cf_api_token   # coller, puis Ctrl-D
  sudo systemctl restart vps-monitor
  ```

## Points d'attention

- **SIEM** : l'installation crée une unité dans `/etc/systemd/system/`. Une alerte « fichier sensible modifié » du
  `siem-agent` à ce moment-là est **attendue**.
- `/etc/cloudflared/config.yml` doit être lisible par `vps-monitor` (`chmod 644`, il ne contient aucun secret ;
  le credential du tunnel est le `.json` à part, qui reste en 600). Sinon, déclare les sites via `SITES=`.
- Données Cloudflare : Analytics 24 h sur le dataset « adaptive » (précis par domaine) ; historique 30 j au niveau
  zone (`uniques` = IP uniques, jour UTC). Cache 5 min pour rester très loin des quotas d'API.
- L'historique CPU/RAM/réseau (1 h) est en mémoire : il repart de zéro à chaque redémarrage du service.
- **Ce dashboard ne remplace pas un uptime externe** : il tourne SUR le VPS et tombe
  avec lui. Garder un uptime externe sur chaque domaine public.
- Les **workers** (services Quadlet sans port, ex. `mailer`) sont découverts via les cgroups
  des utilisateurs `app-*` ; s'ils disparaissent, une alerte « arrêté » est levée.

## Développement

```bash
make test        # go vet + tests unitaires (parseurs /proc, ingress, journald, Cloudflare)
make run         # http://127.0.0.1:9100, sans exigence d'identité Tailscale
CF_DEMO=true make run   # idem avec des données de visite fictives
```

Désinstaller : `sudo tailscale serve --https=443 off && sudo systemctl disable --now vps-monitor && sudo rm -rf /usr/local/bin/vps-monitor /etc/vps-monitor /etc/systemd/system/vps-monitor.service && sudo userdel vps-monitor`.
