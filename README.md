# VPS Monitor

Monitoring dashboard for a Linux server (typical stack: Cloudflare Tunnel · Tailscale · rootless Podman),
**reachable only from the tailnet**. A single static Go binary (~8 MB, ~20 MB of RAM), no dependencies,
embedded web UI.

| Tab | Content | Source |
|---|---|---|
| Overview | **KPIs** (overall status, sites up, 1 h availability, 24 h visits, connections), **active alerts**, detailed CPU (user/sys/iowait/**steal**), memory (apps/cache/swap), disk (+ inodes), **disk I/O**, network, load, **PSI pressure**, 1 h charts, services, **top processes** (mapped to their site/unit), system info, interfaces | `/proc`, `/sys/block`, `/proc/pressure`, `statfs`, `systemctl show` |
| Sites | per site: status, **1 h availability** (minute-by-minute bar), p50/p95 latency, connections, CPU (% and cores), RAM / limit / peak, **OOM kills**, **detected restarts**, uptime, container PSI, 24 h visits and 5xx (Cloudflare); connection / latency / CPU / RAM charts per site | cloudflared ingress, `/proc/net/tcp`, cgroups v2, health checks |
| Visitors | visits, uniques (yesterday vs 7-day average), page views, 4xx/5xx, cache, bandwidth, threats, uniques per day over 30 days, per-domain comparison, and per domain: countries, pages, **referrers, devices, browsers**, HTTP codes, peak hour | Cloudflare GraphQL Analytics API |
| Logs | per site (single service or all of `app-SLUG`), per system service, kernel; errors/warnings/throughput KPIs; filter and **live stream** | `journalctl -o json` |
| Connections | TCP states, inbound connections per port, SSH sessions, tailnet devices, listening ports (with role), outbound destinations | `/proc/net/tcp`, `who`, `tailscale status` |

### Exports

| What | Where | Formats |
|---|---|---|
| **Logs** over a period (15 min → 30 days, or exact dates), with the tab's source, level and filter | Logs tab → *Export logs*; "Logs 24 h ↓" on each site card | `.log` text, CSV (spreadsheet), NDJSON |
| **Metrics** for the last hour (system + each site/worker) | Overview → *1 h metrics (CSV)* | CSV |
| **Full report** (status, alerts, services, processes, history), to attach to an incident | Overview → *Full report (JSON)* | JSON |

Safeguards: same access controls as the rest, 100,000 lines and 31 days max, 2 min max, allow-listed
sources, sanitised file names, **neutralised CSV cells** (`=`, `+`, `-`, `@` prefixed with an apostrophe:
a crafted log message does not run as a formula in a spreadsheet).

### Computed alerts

Recomputed on every sample (5 s), with the time of first detection: site down · failing health check ·
availability < 99 % · OOM kill · site RAM > 85 % of its limit · site restart · disk ≥ 85 / 95 % ·
inodes ≥ 85 % · available RAM < 10 / 5 % · swap > 50 % · steal ≥ 10 % · memory / CPU / I/O PSI · file
descriptors · failed or stopped service · reboot required (unattended-upgrades) · 5xx ≥ 5 % at the Cloudflare edge.

Measured footprint: **~0.4 % of one core and ~18 MB of RAM** (scanning ~420 processes every 5 s).

## Why this architecture

- **No container**: a rootless container sees neither the host's `/proc`, nor the journal, nor other users'
  cgroups. The monitor therefore runs as a native systemd service, under a system user **with no privileges at
  all** (only the `systemd-journal` group), with strict systemd hardening (read-only, no capabilities, 128 MB max).
- **Visitors = Cloudflare**: with no local reverse proxy, traffic reaches the containers directly through the
  tunnel. There is no local access log, so the only reliable source is the Cloudflare edge.
- **Automatic site discovery**: cloudflared's `config.yml` gives `domain → port`. The owner of the socket
  listening on that port (pasta, started by `app-SLUG`) gives the slug, hence the UID, hence the cgroup
  `user@UID.service/app.slice/SLUG.service` and the logs. A newly provisioned site shows up on its own.
- **"Active connections"** = established TCP connections between cloudflared and the container. cloudflared keeps
  a pool of keep-alive connections: it is a concurrency indicator, not a visitor count (see the Visitors tab for that).

## Access: tailnet only

```
Your laptop ──WireGuard──▶ tailscale serve (:443 HTTPS, *.ts.net cert) ──▶ 127.0.0.1:9100 (vps-monitor)
                            └ adds Tailscale-User-Login
```

1. The binary listens **only on `127.0.0.1`**: nothing is exposed, even without a firewall.
2. `tailscale serve` publishes it on the tailnet over HTTPS and injects the identity (`Tailscale-User-Login`) of
   the authenticated peer.
3. The monitor **rejects any request without that identity** (403), and filters on `ALLOWED_TAILSCALE_USERS` if
   set. Tagged nodes (`tag:ci`) have no user identity, so no access.

### Tailscale prerequisites (admin console, once)

**DNS** → enable *MagicDNS* and *HTTPS Certificates*.

**Access Controls** → add port 443 to the existing admin rule:

```jsonc
{ "action": "accept", "src": ["autogroup:admin"], "dst": ["tag:vps:22,443"] },
```

CI (`tag:ci`) stays limited to `tag:vps:22`.

## Installation and deployment

Chain of trust: **build in CI, keyless cosign signature, verification on the server before any install,
health gate + rollback**.

```
git push main ─▶ GitHub Actions: gofmt/vet/tests → govulncheck → static build → tar
                 → cosign sign-blob (keyless, workflow OIDC) ─(tailnet, tag:ci)─▶
app-monitor@server (forced-command) ─▶ sudo -n vps-monitor-deploy
    checks the archive (exact content) → cosign verify-blob (identity = this workflow on main)
    → installs binary + unit → restart → /healthz must report the NEW version
    → otherwise automatic rollback to the previous version
```

- `deploy/ci/vps-monitor-deploy` is the **trust anchor**: installed once as root, it is never shipped by CI
  (so CI cannot loosen its own verification).
- `app-monitor` can run **only** this script, with no argument (`sudoers`), through a key restricted with
  `restrict,command=…` whose `authorized_keys` is owned by root.
- Tested in isolation: invalid archive, extra file, `../` traversal, invalid signature → rejected without
  touching anything; a binary that does not start → rollback.

### First installation (once)

1. **Tailscale** (admin console): *DNS → HTTPS Certificates* enabled; ACL:
   ```jsonc
   { "action": "accept", "src": ["autogroup:admin"], "dst": ["tag:vps:22,443"] },
   { "action": "accept", "src": ["tag:ci"],          "dst": ["tag:vps:22"] }
   ```
   (make sure `tag:ci` does **not** get 443: CI must not read the dashboard).
2. **Service**: `make deploy-manual` (copy + `sudo deploy/install.sh`) creates the `vps-monitor` user, the
   hardened unit, `/etc/vps-monitor/config.env` and `tailscale serve --https=443`.
3. **CI**: generate the key with `ssh-keygen -t ed25519 -N '' -C gha-vps-monitor -f ci_monitor`, then on the
   server run `sudo bash deploy/ci/bootstrap-ci.sh ci_monitor.pub <owner>/vps-monitor`; it prints the GitHub
   secrets to create (`VPS_HOST`, `VPS_SSH_PORT`, `VPS_KNOWN_HOSTS`); add `VPS_SSH_KEY` (private key, then
   **delete the local copy**) and `TS_OAUTH_CLIENT_ID/SECRET`. Finally set the repository variable
   `DEPLOY_ENABLED=true` (without it, CI only tests and builds).

From then on: **`git push` to `main`** = deployment. `make deploy-manual` remains the fallback.

### Configuration (`/etc/vps-monitor/config.env`, kept across deployments)

- **`ALLOWED_TAILSCALE_USERS`**: your Tailscale login.
- **`CF_ZONE_ID`**: from the Cloudflare zone *Overview* page.
- **Cloudflare token** (*Zone · Analytics · Read*, read-only): **not** in `config.env` but stored as a systemd
  credential, never exposed in the process environment:
  ```bash
  sudo install -m 600 /dev/stdin /etc/credstore/vps-monitor.cf_api_token   # paste, then Ctrl-D
  sudo systemctl restart vps-monitor
  ```

## Things to know

- **SIEM**: installation creates a unit in `/etc/systemd/system/`. A "sensitive file modified" alert from
  [mini-siem](https://github.com/mchahb/mini-siem) at that moment is **expected**.
- `/etc/cloudflared/config.yml` must be readable by `vps-monitor` (`chmod 644`; it holds no secret, the tunnel
  credential is the separate `.json`, which stays 600). Otherwise, declare sites with `SITES=`.
- Cloudflare data: 24 h analytics on the "adaptive" dataset (accurate per domain); 30-day history at zone level
  (`uniques` = unique IPs, UTC day). 5 min cache to stay far below API quotas.
- CPU/RAM/network history (1 h) is in memory: it restarts from zero whenever the service restarts.
- **This dashboard does not replace external uptime monitoring**: it runs ON the server and goes down with it.
  Keep an external uptime check on each public domain.
- **Workers** (Quadlet services without a port, e.g. `mailer`) are discovered through the cgroups of `app-*`
  users; if they disappear, a "stopped" alert is raised.

## Development

```bash
make test        # go vet + unit tests (/proc, ingress, journald and Cloudflare parsers)
make run         # http://127.0.0.1:9100, no Tailscale identity required
CF_DEMO=true make run   # same, with fake visitor data
```

Uninstall: `sudo tailscale serve --https=443 off && sudo systemctl disable --now vps-monitor && sudo rm -rf /usr/local/bin/vps-monitor /etc/vps-monitor /etc/systemd/system/vps-monitor.service && sudo userdel vps-monitor`.
