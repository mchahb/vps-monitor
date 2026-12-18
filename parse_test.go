package main

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseHexAddr(t *testing.T) {
	cases := []struct {
		in   string
		ip   string
		port int
	}{
		{"0100007F:0BB9", "127.0.0.1", 3001},
		{"00000000:0898", "0.0.0.0", 2200},
		{"00000000000000000000000001000000:0BBA", "::1", 3002},
	}
	for _, c := range cases {
		ip, port, ok := parseHexAddr(c.in)
		if !ok || !ip.Equal(net.ParseIP(c.ip)) || port != c.port {
			t.Errorf("parseHexAddr(%q) = %v:%d (%v), attendu %s:%d", c.in, ip, port, ok, c.ip, c.port)
		}
	}
	if _, _, ok := parseHexAddr("zz:1"); ok {
		t.Error("entrée invalide acceptée")
	}
}

func TestReadSocketsFile(t *testing.T) {
	content := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:0BB9 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 1 1 0 100 0 0 10 0
   1: 0100007F:0BB9 0100007F:D431 01 00000000:00000000 00:00000000 00000000  1001        0 2 1 0 20 4 30 10 -1
`
	path := filepath.Join(t.TempDir(), "tcp")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	socks := readSocketsFile(path)
	if len(socks) != 2 {
		t.Fatalf("attendu 2 sockets, obtenu %d", len(socks))
	}
	if socks[0].State != "LISTEN" || socks[0].UID != 1001 || socks[0].LocalPort != 3001 {
		t.Errorf("socket 0 inattendu: %+v", socks[0])
	}
	if socks[1].State != "ESTABLISHED" || socks[1].RemotePort != 0xD431 {
		t.Errorf("socket 1 inattendu: %+v", socks[1])
	}
}

func TestParseCloudflaredIngress(t *testing.T) {
	cfg := `tunnel: abc
credentials-file: /etc/cloudflared/abc.json
ingress:
  - hostname: example.com
    service: http://127.0.0.1:3002
  # - hostname: old.example.com
  #   service: http://127.0.0.1:3009
  - hostname: "app.example.com"
    service: http://localhost:3001
  - hostname: www.example.com
    service: http://127.0.0.1:3002
  - service: http_status:404
`
	path := filepath.Join(t.TempDir(), "config.yml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := parseCloudflaredIngress(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("attendu 2 ports, obtenu %v", got)
	}
	if h := got[3002]; len(h) != 2 || h[0] != "example.com" || h[1] != "www.example.com" {
		t.Errorf("port 3002: %v", h)
	}
	if h := got[3001]; len(h) != 1 || h[0] != "app.example.com" {
		t.Errorf("port 3001: %v", h)
	}
	if _, ok := got[3009]; ok {
		t.Error("une règle commentée a été prise en compte")
	}
}

func TestDiscoverSites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yml")
	os.WriteFile(path, []byte("ingress:\n  - hostname: app.example.com\n    service: http://127.0.0.1:3001\n  - hostname: example.com\n    service: http://127.0.0.1:3002\n"), 0o600)
	cfg := &Config{CloudflaredCfg: path, SiteUserPrefix: "app-", SiteOverrides: []SiteOverride{{Slug: "extra", Port: 3005}}}
	socks := []Socket{{LocalIP: net.ParseIP("127.0.0.1"), LocalPort: 3001, State: "LISTEN", UID: 1001}}
	users := map[int]string{1001: "app-blog", 1002: "app-shop"}

	sites, err := discoverSites(cfg, socks, users)
	if err != nil {
		t.Fatal(err)
	}
	if len(sites) != 3 {
		t.Fatalf("attendu 3 sites, obtenu %+v", sites)
	}
	// Port en écoute -> slug déduit de l'utilisateur propriétaire, pas du domaine.
	if sites[0].Slug != "blog" || sites[0].UID != 1001 {
		t.Errorf("site 3001: %+v", sites[0])
	}
	// Site arrêté sans utilisateur correspondant : slug déduit du domaine.
	if sites[1].Slug != "example" || sites[1].UID != -1 {
		t.Errorf("site 3002: %+v", sites[1])
	}
	if sites[2].Slug != "extra" || sites[2].Port != 3005 {
		t.Errorf("site override: %+v", sites[2])
	}
}

func TestParseJournalLine(t *testing.T) {
	line := `{"__REALTIME_TIMESTAMP":"1759090000123456","PRIORITY":"3","SYSLOG_IDENTIFIER":"cloudflared","_SYSTEMD_UNIT":"cloudflared.service","MESSAGE":"connexion perdue"}`
	e, ok := parseJournalLine([]byte(line))
	if !ok || e.T != 1759090000123 || e.Priority != 3 || e.Ident != "cloudflared" || e.Unit != "cloudflared.service" || e.Message != "connexion perdue" {
		t.Errorf("entrée inattendue: %+v", e)
	}
	// MESSAGE binaire (non UTF-8) : journald l'encode en tableau d'octets.
	e, ok = parseJournalLine([]byte(`{"MESSAGE":[104,105],"CONTAINER_NAME":"systemd-shop"}`))
	if !ok || e.Message != "hi" || e.Ident != "systemd-shop" || e.Priority != 6 {
		t.Errorf("entrée binaire inattendue: %+v", e)
	}
	if _, ok := parseJournalLine([]byte("pas du json")); ok {
		t.Error("ligne invalide acceptée")
	}
}

func TestJournalArgsWhitelist(t *testing.T) {
	a := &App{cfg: &Config{SystemUnits: []string{"cloudflared"}}, sampler: newSampler(&Config{})}
	if _, err := a.journalArgs("unit:sshd; rm -rf /", ""); err == nil {
		t.Error("unité hors liste blanche acceptée")
	}
	if _, err := a.journalArgs("site:inconnu", ""); err == nil {
		t.Error("site inconnu accepté")
	}
	if _, err := a.journalArgs("all", "9"); err == nil {
		t.Error("priorité hors bornes acceptée")
	}
	args, err := a.journalArgs("unit:cloudflared", "4")
	if err != nil || len(args) != 4 || args[1] != "cloudflared" || args[3] != "4" {
		t.Errorf("args inattendus: %v (%v)", args, err)
	}
}

func TestBuildHostStats(t *testing.T) {
	since := time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC)
	hourly := []hourRow{
		{host: "a.com", hour: "2026-09-28T00:00:00Z", count: 10, visits: 3},
		{host: "a.com", hour: "2026-09-28T05:00:00Z", count: 5, visits: 2},
		{host: "b.com", hour: "2026-09-28T23:00:00Z", count: 100, visits: 40},
		{host: "b.com", hour: "2026-09-29T02:00:00Z", count: 7, visits: 1}, // hors fenêtre : total oui, histogramme non
	}
	panels := map[string][]rowDim{
		"countries": {{host: "a.com", name: "XX", count: 9}},
		"statuses":  {{host: "b.com", name: "200", count: 90}, {host: "b.com", name: "502", count: 6}, {host: "b.com", name: "404", count: 4}},
		"cache":     {{host: "b.com", name: "hit", count: 25}, {host: "b.com", name: "dynamic", count: 75}},
		"referers":  {{host: "a.com", name: "", count: 3}},
	}
	hosts := buildHostStats(hourly, panels, since)
	if len(hosts) != 2 || hosts[0].Host != "b.com" {
		t.Fatalf("ordre inattendu: %+v", hosts)
	}
	b, a := hosts[0], hosts[1]
	if b.Requests != 107 || b.Hourly[23].Visits != 40 || b.PeakHour != since.Add(23*time.Hour).Unix() {
		t.Errorf("b.com: %+v", b)
	}
	if b.Err5xxPct != 6 || b.Err4xxPct != 4 || b.CachedPct != 25 {
		t.Errorf("taux b.com: 5xx=%v 4xx=%v cache=%v", b.Err5xxPct, b.Err4xxPct, b.CachedPct)
	}
	if a.Visits != 5 || a.Hourly[0].Requests != 10 || a.Hourly[5].Visits != 2 || len(a.Hourly) != 24 {
		t.Errorf("a.com: %+v", a)
	}
	if c := a.Breakdowns["countries"]; len(c) != 1 || c[0].Name != "Inconnu" {
		t.Errorf("pays: %+v", c)
	}
	if r := a.Breakdowns["referers"]; len(r) != 1 || r[0].Name != "(accès direct)" {
		t.Errorf("référents: %+v", r)
	}
}

func TestCPUDelta(t *testing.T) {
	prev := cpuTimes{user: 100, system: 50, idle: 800, iowait: 20, steal: 10}
	cur := cpuTimes{user: 160, system: 70, idle: 880, iowait: 40, steal: 30, softirq: 20}
	b := cpuDelta(prev, cur) // total delta = 60+20+80+20+20+20 = 220
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.01 }
	if !near(b.User, 100*60.0/220) || !near(b.Steal, 100*20.0/220) || !near(b.IOWait, 100*20.0/220) {
		t.Errorf("répartition: %+v", b)
	}
	// iowait n'est pas du temps CPU occupé.
	if !near(b.Total, 100*(60+20+20+20)/220.0) {
		t.Errorf("total: %v", b.Total)
	}
	if (cpuDelta(cur, prev) != CPUBreakdown{}) {
		t.Error("compteurs qui reculent : doit renvoyer zéro")
	}
}

func TestHealthSummary(t *testing.T) {
	var hist []HealthPoint
	for i := 1; i <= 20; i++ {
		hist = append(hist, HealthPoint{T: int64(i), OK: i != 7, Lat: int64(i)})
	}
	avail, fails, p50, p95, last := healthSummary(hist)
	if avail != 95 || fails != 1 || last != 7 || p50 != 11 || p95 != 20 {
		t.Errorf("avail=%v fails=%d p50=%d p95=%d last=%d", avail, fails, p50, p95, last)
	}
	if a, _, _, _, _ := healthSummary(nil); a != -1 {
		t.Error("sans mesure : -1 attendu")
	}
}

func TestReadProcStatSelf(t *testing.T) {
	p, ok := readProcStat(os.Getpid())
	if !ok || p.comm == "" || p.rss == 0 || p.threads < 1 || p.uid != os.Getuid() {
		t.Errorf("stat inattendu: %+v", p)
	}
}

func TestResolveUser(t *testing.T) {
	users := map[int]string{1001: "app-shop"}
	subs := []subUIDRange{{"app-shop", 100000, 165536}}
	if got := resolveUser(1001, users, subs); got != "app-shop" {
		t.Error(got)
	}
	if got := resolveUser(100999, users, subs); got != "app-shop (conteneur)" {
		t.Error(got)
	}
	if got := resolveUser(4242, users, subs); got != "4242" {
		t.Error(got)
	}
}

func TestComputeAlerts(t *testing.T) {
	s := &Snapshot{
		Mem:   MemInfo{Total: 100, Available: 4},
		Disks: []DiskInfo{{Path: "/", Pct: 90, Avail: 1 << 30}},
		CPU:   CPUBreakdown{Steal: 15},
		Sites: []SiteStatus{
			{Site: Site{Slug: "down", Port: 3001}, Listening: false},
			{Site: Site{Slug: "ok", Port: 3002}, Listening: true, Health: Health{OK: true, CheckedAt: 1}, Availability: 100, OOMKills: 2},
		},
		Units: []UnitStatus{{Name: "cloudflared", Active: "failed"}, {Name: "ufw", Active: "active", Sub: "exited"}},
		Host:  HostInfo{RebootRequired: true},
	}
	got := map[string]string{}
	for _, a := range computeAlerts(s) {
		got[a.Key] = a.Level
	}
	want := map[string]string{
		"site-down:down": "critical", "site-oom:ok": "warning", "disk:/": "warning",
		"mem": "critical", "steal": "warning", "unit:cloudflared": "critical", "reboot": "info",
	}
	for k, lvl := range want {
		if got[k] != lvl {
			t.Errorf("alerte %s : %q, attendu %q (toutes : %v)", k, got[k], lvl, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("alertes en trop : %v", got)
	}
}

func TestSummarizeConnections(t *testing.T) {
	lo := net.ParseIP("127.0.0.1")
	socks := []Socket{
		{LocalIP: net.IPv4zero, LocalPort: 2200, State: "LISTEN"},
		{LocalIP: lo, LocalPort: 3001, State: "LISTEN", UID: 1001},
		{LocalIP: net.ParseIP("100.64.0.1"), LocalPort: 2200, RemoteIP: net.ParseIP("100.64.0.2"), RemotePort: 50000, State: "ESTABLISHED"},
		{LocalIP: lo, LocalPort: 3001, RemoteIP: lo, RemotePort: 40000, State: "ESTABLISHED"},
		{LocalIP: lo, LocalPort: 40000, RemoteIP: lo, RemotePort: 3001, State: "ESTABLISHED"},
		{LocalIP: net.ParseIP("10.0.0.5"), LocalPort: 51000, RemoteIP: net.ParseIP("198.41.200.1"), RemotePort: 7844, State: "ESTABLISHED"},
		{LocalIP: lo, LocalPort: 40001, RemoteIP: lo, RemotePort: 3001, State: "TIME_WAIT"},
	}
	s := summarizeConnections(socks, map[int]string{1001: "app-blog"}, 2200, map[int]string{3001: "blog", 2200: "SSH"})
	if s.Established != 4 || s.States["TIME_WAIT"] != 1 {
		t.Errorf("compteurs: %+v", s)
	}
	if len(s.SSHSessions) != 1 || s.SSHSessions[0].IP != "100.64.0.2" {
		t.Errorf("ssh: %+v", s.SSHSessions)
	}
	if len(s.Outbound) != 1 || s.Outbound[0].IP != "198.41.200.1" {
		t.Errorf("sortant: %+v", s.Outbound)
	}
	if len(s.Inbound) != 2 {
		t.Errorf("entrant: %+v", s.Inbound)
	}
	if len(s.Listeners) != 2 || s.Listeners[1].User != "app-blog" {
		t.Errorf("listeners: %+v", s.Listeners)
	}
}

func TestPickUnit(t *testing.T) {
	cases := []struct {
		slug string
		svcs []string
		want string
	}{
		{"shop", []string{"shop.service"}, "shop.service"},
		{"api", []string{"api-worker.service"}, "api-worker.service"}, // app-api : nom libre
		{"x", []string{"a.service", "b.service"}, "x.service"},        // ambigu : convention
		{"y", nil, "y.service"},                                       // arrêté
	}
	for _, c := range cases {
		if got := pickUnit(c.slug, c.svcs); got != c.want {
			t.Errorf("pickUnit(%q, %v) = %q, attendu %q", c.slug, c.svcs, got, c.want)
		}
	}
}

func TestWorkerAlerts(t *testing.T) {
	s := &Snapshot{Sites: []SiteStatus{
		{Site: Site{Slug: "mailer", Kind: "worker", Unit: "mailer.service"}, Running: false},
		{Site: Site{Slug: "api-worker", Kind: "worker"}, Running: true},
	}}
	got := map[string]string{}
	for _, a := range computeAlerts(s) {
		got[a.Key] = a.Level
	}
	if got["worker-down:mailer"] != "critical" || len(got) != 1 {
		t.Errorf("alertes workers : %v", got)
	}
}

func TestSnapshotJSONNeverNull(t *testing.T) {
	s := newSampler(&Config{CloudflaredCfg: "/nonexistent", SampleInterval: 5, SiteUserPrefix: "zz-none-"})
	s.tick(context.Background())
	b, _ := json.Marshal(s.snapshot(true))
	for _, k := range []string{`"sites":null`, `"alerts":null`, `"units":null`, `"disks":null`, `"ifaces":null`} {
		if strings.Contains(string(b), k) {
			t.Errorf("%s dans le JSON : l'UI planterait", k)
		}
	}
}

func TestReadCredential(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "vps-monitor.cf_api_token"), []byte("  secret-token\n"), 0o600)
	t.Setenv("CREDENTIALS_DIRECTORY", dir)
	if got := readCredential("vps-monitor.cf_api_token"); got != "secret-token" {
		t.Errorf("credential = %q", got)
	}
	if got := readCredential("absent"); got != "" {
		t.Errorf("credential absent = %q", got)
	}
	t.Setenv("CF_API_TOKEN", "")
	t.Setenv("CF_ZONE_ID", "zone")
	cfg, err := loadConfig()
	if err != nil || cfg.CFAPIToken != "secret-token" {
		t.Errorf("loadConfig n'a pas lu le credential : %q (%v)", cfg.CFAPIToken, err)
	}
}

func TestHealthzWithoutAuth(t *testing.T) {
	a := &App{cfg: &Config{RequireTSHeader: true}, sampler: newSampler(&Config{})}
	h := a.routes()
	for path, want := range map[string]int{"/healthz": 200, "/api/overview": 403, "/": 403} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = "127.0.0.1:5000"
		h.ServeHTTP(rr, req)
		if rr.Code != want {
			t.Errorf("%s : HTTP %d, attendu %d", path, rr.Code, want)
		}
	}
}

func TestSitesDomainsNeverNull(t *testing.T) {
	// Site déclaré sans domaine (et, sur le VPS, les workers) : "domains" doit valoir [].
	cfg := &Config{CloudflaredCfg: "/nonexistent", SiteUserPrefix: "zz-none-", SiteOverrides: []SiteOverride{{Slug: "nodomain", Port: 3999}}}
	sites, err := discoverSites(cfg, nil, map[int]string{})
	if err != nil || len(sites) != 1 {
		t.Fatalf("sites=%v err=%v", sites, err)
	}
	b, _ := json.Marshal(sites)
	if strings.Contains(string(b), `"domains":null`) {
		t.Errorf("domains null dans %s", b)
	}
}

func TestParseExportRange(t *testing.T) {
	now := time.Date(2026, 9, 29, 14, 0, 0, 0, time.UTC)
	from, to, err := parseExportRange("24h", "", "", now)
	if err != nil || to != now || now.Sub(from) != 24*time.Hour {
		t.Errorf("24h: %v %v %v", from, to, err)
	}
	if _, _, err := parseExportRange("", "", "", now); err != nil {
		t.Errorf("défaut 1h refusé : %v", err)
	}
	from, to, err = parseExportRange("", "2026-09-29T10:00", "2026-09-29T12:30", now)
	if err != nil || from.Hour() != 10 || to.Minute() != 30 {
		t.Errorf("bornes : %v %v %v", from, to, err)
	}
	for _, c := range [][3]string{
		{"1y", "", ""}, // préréglage inconnu
		{"", "2026-09-29T12:00", "2026-09-29T10:00"}, // fin avant début
		{"", "2026-08-01T00:00", "2026-09-29T00:00"}, // > 31 jours
		{"", "hier; rm -rf /", ""},                   // date invalide
	} {
		if _, _, err := parseExportRange(c[0], c[1], c[2], now); err == nil {
			t.Errorf("accepté à tort : %v", c)
		}
	}
}

func TestCSVSafeAndFilename(t *testing.T) {
	for in, want := range map[string]string{
		"=HYPERLINK(\"http://x\")": "'=HYPERLINK(\"http://x\")",
		"+1":                       "'+1", "-cmd": "'-cmd", "@SUM(A1)": "'@SUM(A1)", "normal": "normal", "": "",
	} {
		if got := csvSafe(in); got != want {
			t.Errorf("csvSafe(%q) = %q", in, got)
		}
	}
	if got := exportFilename("vps-logs", "site:blog", "Foo\"\r\nX: y"); got != "vps-logs-site-blog-foo-x-y" {
		t.Errorf("exportFilename = %q", got)
	}
}

func TestLogExportEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("journalctl"); err != nil {
		t.Skip("journalctl absent")
	}
	a := &App{cfg: &Config{}, sampler: newSampler(&Config{}), streamSlots: make(chan struct{}, 2)}
	for _, format := range []string{"txt", "csv", "json"} {
		rr := httptest.NewRecorder()
		a.handleLogExport(rr, httptest.NewRequest("GET", "/api/logs/export?source=all&range=15m&format="+format, nil))
		if rr.Code != 200 {
			t.Fatalf("%s : HTTP %d %s", format, rr.Code, rr.Body.String())
		}
		cd := rr.Header().Get("Content-Disposition")
		if !strings.HasPrefix(cd, `attachment; filename="vps-logs-all-`) {
			t.Errorf("%s : Content-Disposition %q", format, cd)
		}
		if format == "csv" && !strings.HasPrefix(rr.Body.String(), "time,priority,level,ident,unit,message") {
			t.Errorf("csv sans en-tête : %.80q", rr.Body.String())
		}
	}
	rr := httptest.NewRecorder()
	a.handleLogExport(rr, httptest.NewRequest("GET", "/api/logs/export?source=unit:evil&range=1h", nil))
	if rr.Code != 400 {
		t.Errorf("source hors liste blanche : HTTP %d", rr.Code)
	}
}
