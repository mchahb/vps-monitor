package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config est lue depuis l'environnement (EnvironmentFile= de l'unité systemd).
type Config struct {
	ListenAddr      string
	AllowedUsers    []string // logins Tailscale autorisés (vide = tout utilisateur du tailnet)
	RequireTSHeader bool     // exige l'en-tête Tailscale-User-Login posé par `tailscale serve`
	CloudflaredCfg  string
	SiteOverrides   []SiteOverride
	HealthPath      string
	SystemUnits     []string
	SSHPort         int
	DiskPaths       []string
	CFAPIToken      string
	CFZoneID        string
	CFDemo          bool // données Cloudflare fictives, pour tester l'interface sans token
	SampleInterval  int
	SiteUserPrefix  string
}

// SiteOverride permet de déclarer un site à la main (slug:port:domaine).
type SiteOverride struct {
	Slug   string
	Port   int
	Domain string
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func loadConfig() (*Config, error) {
	c := &Config{
		ListenAddr:      env("LISTEN_ADDR", "127.0.0.1:9100"),
		AllowedUsers:    splitList(env("ALLOWED_TAILSCALE_USERS", "")),
		RequireTSHeader: env("REQUIRE_TAILSCALE_HEADER", "true") == "true",
		CloudflaredCfg:  env("CLOUDFLARED_CONFIG", "/etc/cloudflared/config.yml"),
		HealthPath:      env("HEALTH_PATH", "/api/health"),
		SystemUnits:     splitList(env("SYSTEM_UNITS", "cloudflared,tailscaled,ssh,siem-agent,auditd,ufw,vps-monitor")),
		DiskPaths:       splitList(env("DISK_PATHS", "/")),
		CFAPIToken:      env("CF_API_TOKEN", ""),
		CFZoneID:        env("CF_ZONE_ID", ""),
		CFDemo:          env("CF_DEMO", "false") == "true",
		SiteUserPrefix:  env("SITE_USER_PREFIX", "app-"),
	}
	// Token Cloudflare : de préférence via LoadCredential= (systemd), jamais exposé dans
	// l'environnement du processus ni hérité par les commandes qu'il lance.
	if c.CFAPIToken == "" {
		c.CFAPIToken = readCredential("vps-monitor.cf_api_token")
	}
	var err error
	if c.SSHPort, err = strconv.Atoi(env("SSH_PORT", "22")); err != nil {
		return nil, fmt.Errorf("SSH_PORT invalide: %w", err)
	}
	if c.SampleInterval, err = strconv.Atoi(env("SAMPLE_INTERVAL_SECONDS", "5")); err != nil || c.SampleInterval < 1 {
		return nil, fmt.Errorf("SAMPLE_INTERVAL_SECONDS invalide")
	}
	for _, entry := range splitList(env("SITES", "")) {
		parts := strings.SplitN(entry, ":", 3)
		if len(parts) < 2 {
			return nil, fmt.Errorf("SITES: entrée invalide %q (attendu slug:port[:domaine])", entry)
		}
		port, err := strconv.Atoi(parts[1])
		if err != nil {
			return nil, fmt.Errorf("SITES: port invalide dans %q", entry)
		}
		o := SiteOverride{Slug: parts[0], Port: port}
		if len(parts) == 3 {
			o.Domain = parts[2]
		}
		c.SiteOverrides = append(c.SiteOverrides, o)
	}
	return c, nil
}

// readCredential lit un credential systemd ($CREDENTIALS_DIRECTORY/<nom>), vide si absent.
func readCredential(name string) string {
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
