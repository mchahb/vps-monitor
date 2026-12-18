package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Site struct {
	Slug    string   `json:"slug"`
	Kind    string   `json:"kind"` // "site" (port loopback + domaine) ou "worker" (service sans port)
	Unit    string   `json:"unit"` // unité systemd --user (Quadlet), ex. api-worker.service
	Domains []string `json:"domains"`
	Port    int      `json:"port"` // 0 pour un worker
	User    string   `json:"user"`
	UID     int      `json:"uid"` // -1 si l'utilisateur du site est introuvable
}

// userServices liste les services Quadlet (app.slice) d'un utilisateur rootless.
func userServices(uid int) []string {
	dir := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/app.slice", uid, uid)
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() || !strings.HasSuffix(n, ".service") || strings.HasPrefix(n, "dbus") || strings.HasPrefix(n, "podman") ||
			strings.HasPrefix(n, "app-") || strings.Contains(n, "@") { // applis de bureau (xdg), pas des Quadlet
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// pickUnit choisit l'unité d'un site : SLUG.service selon la convention, sinon
// l'unique service de l'utilisateur (ex. app-api -> api-worker.service).
func pickUnit(slug string, services []string) string {
	if contains(services, slug+".service") || len(services) != 1 {
		return slug + ".service"
	}
	return services[0]
}

type Health struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status"`
	LatencyMs int64  `json:"latencyMs"`
	Error     string `json:"error,omitempty"`
	CheckedAt int64  `json:"checkedAt"`
}

type HealthPoint struct {
	T   int64 `json:"t"`
	OK  bool  `json:"ok"`
	Lat int64 `json:"lat"` // ms
}

type SiteStatus struct {
	Site
	Running     bool    `json:"running"` // site : écoute sur son port ; worker : processus présents
	Listening   bool    `json:"listening"`
	Health      Health  `json:"health"`
	Connections int     `json:"connections"`
	CgroupFound bool    `json:"cgroupFound"`
	MemBytes    uint64  `json:"memBytes"`
	MemPeak     uint64  `json:"memPeak"`  // pic depuis le démarrage du service (memory.peak)
	MemLimit    uint64  `json:"memLimit"` // 0 = pas de limite trouvée
	CPUPct      float64 `json:"cpuPct"`   // % de la capacité CPU totale de la machine
	Pids        int     `json:"pids"`
	PSI         PSI     `json:"psi"`
	OOMKills    uint64  `json:"oomKills"` // processus tués pour dépassement de la limite mémoire
	StartedAt   int64   `json:"startedAt"`
	Restarts1h  int     `json:"restarts1h"`
	LastRestart int64   `json:"lastRestart"`

	// Disponibilité calculée sur les health checks de la dernière heure.
	Availability float64       `json:"availability"` // %, -1 si aucune mesure
	Checks       int           `json:"checks"`
	Failures     int           `json:"failures"`
	LatP50       int64         `json:"latP50"`
	LatP95       int64         `json:"latP95"`
	LastIncident int64         `json:"lastIncident"`
	HealthHist   []HealthPoint `json:"healthHistory,omitempty"`
}

// readOOMKills lit memory.events (hiérarchique : inclut le cgroup du conteneur).
func readOOMKills(dir string) uint64 {
	b, err := os.ReadFile(filepath.Join(dir, "memory.events"))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "oom_kill "); ok {
			n, _ := strconv.ParseUint(v, 10, 64)
			return n
		}
	}
	return 0
}

// healthSummary calcule disponibilité et percentiles de latence.
func healthSummary(hist []HealthPoint) (avail float64, fails int, p50, p95, lastIncident int64) {
	if len(hist) == 0 {
		return -1, 0, 0, 0, 0
	}
	lats := make([]int64, 0, len(hist))
	for _, h := range hist {
		if h.OK {
			lats = append(lats, h.Lat)
		} else {
			fails++
			lastIncident = h.T
		}
	}
	avail = 100 * float64(len(hist)-fails) / float64(len(hist))
	if len(lats) > 0 {
		sort.Slice(lats, func(i, j int) bool { return lats[i] < lats[j] })
		pct := func(p float64) int64 { return lats[min(len(lats)-1, int(p*float64(len(lats))))] }
		p50, p95 = pct(0.50), pct(0.95)
	}
	return
}

var serviceRe = regexp.MustCompile(`^\s*-?\s*service:\s*https?://(127\.0\.0\.1|localhost|\[::1\]):(\d+)`)
var hostnameRe = regexp.MustCompile(`^\s*-?\s*hostname:\s*["']?([^"'\s]+)`)

// parseCloudflaredIngress extrait les paires hostname -> port loopback de config.yml.
// Parseur volontairement minimal (pas de dépendance YAML) : suffit pour le format d'ingress cloudflared courant.
func parseCloudflaredIngress(path string) (map[int][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[int][]string{}
	var host string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := hostnameRe.FindStringSubmatch(line); m != nil {
			host = m[1]
			continue
		}
		if m := serviceRe.FindStringSubmatch(line); m != nil && host != "" {
			port, _ := strconv.Atoi(m[2])
			out[port] = append(out[port], host)
		}
		if strings.Contains(line, "service:") {
			host = ""
		}
	}
	return out, sc.Err()
}

// discoverSites croise l'ingress cloudflared avec le propriétaire du socket en écoute :
// avec Podman rootless, le port loopback est ouvert par pasta sous l'UID app-SLUG.
func discoverSites(cfg *Config, socks []Socket, users map[int]string) ([]Site, error) {
	ingress, ingressErr := parseCloudflaredIngress(cfg.CloudflaredCfg)
	if ingress == nil {
		ingress = map[int][]string{}
	}
	listenerUID := map[int]int{}
	for _, s := range socks {
		if s.State == "LISTEN" && s.LocalIP.IsLoopback() {
			listenerUID[s.LocalPort] = s.UID
		}
	}
	byPort := map[int]*Site{}
	for port, hosts := range ingress {
		byPort[port] = &Site{Port: port, Domains: hosts, UID: -1}
	}
	for _, o := range cfg.SiteOverrides {
		s, ok := byPort[o.Port]
		if !ok {
			s = &Site{Port: o.Port, UID: -1}
			byPort[o.Port] = s
		}
		s.Slug = o.Slug
		if o.Domain != "" && !contains(s.Domains, o.Domain) {
			s.Domains = append(s.Domains, o.Domain)
		}
	}
	sites := make([]Site, 0, len(byPort))
	for port, s := range byPort {
		if uid, ok := listenerUID[port]; ok {
			s.UID = uid
			s.User = users[uid]
		}
		if s.Slug == "" {
			if slug, ok := strings.CutPrefix(s.User, cfg.SiteUserPrefix); ok && slug != "" {
				s.Slug = slug
			} else if len(s.Domains) > 0 {
				s.Slug = strings.Split(s.Domains[0], ".")[0]
			} else {
				s.Slug = fmt.Sprintf("port-%d", port)
			}
		}
		// Site arrêté : on retrouve quand même son utilisateur via la convention app-SLUG.
		if s.UID < 0 {
			for uid, name := range users {
				if name == cfg.SiteUserPrefix+s.Slug {
					s.UID, s.User = uid, name
				}
			}
		}
		s.Kind = "site"
		sites = append(sites, *s)
	}

	// Services de chaque utilisateur app-* : ceux qui ne servent aucun site sont des workers.
	svcByUID := map[int][]string{}
	for uid, name := range users {
		if strings.HasPrefix(name, cfg.SiteUserPrefix) {
			svcByUID[uid] = userServices(uid)
		}
	}
	used := map[string]bool{}
	for i := range sites {
		sites[i].Unit = pickUnit(sites[i].Slug, svcByUID[sites[i].UID])
		used[fmt.Sprintf("%d/%s", sites[i].UID, sites[i].Unit)] = true
	}
	for uid, svcs := range svcByUID {
		for _, unit := range svcs {
			if used[fmt.Sprintf("%d/%s", uid, unit)] {
				continue
			}
			sites = append(sites, Site{Slug: strings.TrimSuffix(unit, ".service"), Kind: "worker", Unit: unit, UID: uid, User: users[uid]})
		}
	}
	// Listes jamais nulles dans le JSON (un worker n'a pas de domaine) : l'UI itère dessus.
	for i := range sites {
		if sites[i].Domains == nil {
			sites[i].Domains = []string{}
		}
	}
	// Sites par port, puis workers par nom.
	sort.Slice(sites, func(i, j int) bool {
		if (sites[i].Port == 0) != (sites[j].Port == 0) {
			return sites[i].Port != 0
		}
		if sites[i].Port != sites[j].Port {
			return sites[i].Port < sites[j].Port
		}
		return sites[i].Slug < sites[j].Slug
	})
	if ingressErr != nil && len(sites) == 0 {
		return nil, fmt.Errorf("lecture %s: %w", cfg.CloudflaredCfg, ingressErr)
	}
	return sites, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// cgroupDir localise le cgroup du service Quadlet rootless (le conteneur y vit avec --cgroups=split).
func cgroupDir(s Site) string {
	if s.UID < 0 {
		return ""
	}
	unit := s.Unit
	if unit == "" {
		unit = s.Slug + ".service"
	}
	dir := fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service/app.slice/%s", s.UID, s.UID, unit)
	if _, err := os.Stat(dir); err == nil {
		return dir
	}
	return ""
}

func readUintFile(path string) (uint64, bool) {
	n, err := strconv.ParseUint(readFirstLine(path), 10, 64)
	return n, err == nil
}

func readCPUUsageUsec(dir string) (uint64, bool) {
	f, err := os.Open(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return 0, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "usage_usec "); ok {
			n, err := strconv.ParseUint(v, 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}

// memLimit renvoie la limite mémoire du service, ou à défaut celle d'un sous-cgroup
// (le --memory=512m de Podman s'applique au cgroup du conteneur, pas au service).
func memLimit(dir string) uint64 {
	if n, ok := readUintFile(filepath.Join(dir, "memory.max")); ok {
		return n
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			if n, ok := readUintFile(filepath.Join(dir, e.Name(), "memory.max")); ok {
				return n
			}
		}
	}
	return 0
}

func checkHealth(ctx context.Context, client *http.Client, port int, path string) Health {
	h := Health{CheckedAt: time.Now().Unix()}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	start := time.Now()
	resp, err := client.Do(req)
	h.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		h.Error = err.Error()
		return h
	}
	resp.Body.Close()
	h.Status = resp.StatusCode
	h.OK = resp.StatusCode >= 200 && resp.StatusCode < 400
	return h
}

func checkAllHealth(ctx context.Context, client *http.Client, sites []Site, path string) map[int]Health {
	out := map[int]Health{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, s := range sites {
		if s.Port == 0 { // worker : pas d'endpoint HTTP
			continue
		}
		wg.Add(1)
		go func(port int) {
			defer wg.Done()
			h := checkHealth(ctx, client, port, path)
			mu.Lock()
			out[port] = h
			mu.Unlock()
		}(s.Port)
	}
	wg.Wait()
	return out
}
