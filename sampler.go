package main

import (
	"context"
	"log"
	"net/http"
	"runtime"
	"sort"
	"sync"
	"time"
)

const historyWindow = time.Hour

// SitePoint : échantillon d'un site dans l'historique.
type SitePoint struct {
	Conns int     `json:"c"`
	CPU   float64 `json:"cpu"`
	Mem   uint64  `json:"mem"`
}

// Point : un échantillon de l'historique (mémoire uniquement, 1 h glissante).
type Point struct {
	T        int64                `json:"t"`
	CPU      float64              `json:"cpu"`
	Steal    float64              `json:"steal"`
	IOWait   float64              `json:"iowait"`
	Mem      float64              `json:"mem"` // %
	Load1    float64              `json:"load1"`
	RxBps    float64              `json:"rxBps"`
	TxBps    float64              `json:"txBps"`
	ReadBps  float64              `json:"readBps"`
	WriteBps float64              `json:"writeBps"`
	PSICPU   float64              `json:"psiCpu"` // avg10
	PSIMem   float64              `json:"psiMem"`
	PSIIO    float64              `json:"psiIo"`
	Sites    map[string]SitePoint `json:"sites"`
}

type DiskIORates struct {
	ReadBps  float64 `json:"readBps"`
	WriteBps float64 `json:"writeBps"`
	Util     float64 `json:"util"` // % du temps où le disque était occupé (moyenne des disques)
	Disks    int     `json:"disks"`
}

type NetRates struct {
	RxBps  float64      `json:"rxBps"`
	TxBps  float64      `json:"txBps"`
	Ifaces []IfaceStats `json:"ifaces"`
}

type TCPCounts struct {
	Established int `json:"established"`
	TimeWait    int `json:"timeWait"`
	Listen      int `json:"listen"`
	SSH         int `json:"ssh"`
}

type Snapshot struct {
	Host           HostInfo     `json:"host"`
	CPU            CPUBreakdown `json:"cpu"`
	Mem            MemInfo      `json:"mem"`
	Disks          []DiskInfo   `json:"disks"`
	DiskIO         DiskIORates  `json:"diskIO"`
	Net            NetRates     `json:"net"`
	PSI            PSI          `json:"psi"`
	TCP            TCPCounts    `json:"tcp"`
	Sites          []SiteStatus `json:"sites"`
	SitesErr       string       `json:"sitesError,omitempty"`
	Units          []UnitStatus `json:"units"`
	TopCPU         []ProcInfo   `json:"topCpu"`
	TopMem         []ProcInfo   `json:"topMem"`
	Alerts         []Alert      `json:"alerts"`
	History        []Point      `json:"history,omitempty"`
	UpdatedAt      int64        `json:"updatedAt"`
	SampleInterval int          `json:"sampleInterval"`
}

type Sampler struct {
	cfg         *Config
	client      *http.Client
	extraAlerts func() []Alert // alertes externes (Cloudflare), optionnel

	// État interne : uniquement manipulé par la goroutine de tick.
	lastCPU     cpuTimes
	lastNet     map[string]netCounters
	lastDisk    diskIO
	lastProcs   map[int]procSample
	lastSiteCPU map[string]uint64
	lastAt      time.Time
	tickCount   int
	health      map[int]Health
	units       []UnitStatus
	siteStart   map[string]int64
	restarts    map[string][]int64
	alertSince  map[string]int64
	workers     map[string]Site // workers déjà vus : s'ils disparaissent, on alerte au lieu de les oublier

	// Partagé avec les handlers HTTP.
	mu         sync.RWMutex
	snap       Snapshot
	history    []Point
	healthHist map[string][]HealthPoint
}

func newSampler(cfg *Config) *Sampler {
	return &Sampler{
		cfg:         cfg,
		client:      &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		health:      map[int]Health{},
		lastNet:     map[string]netCounters{},
		lastProcs:   map[int]procSample{},
		lastSiteCPU: map[string]uint64{},
		siteStart:   map[string]int64{},
		restarts:    map[string][]int64{},
		alertSince:  map[string]int64{},
		workers:     map[string]Site{},
		healthHist:  map[string][]HealthPoint{},
	}
}

func (s *Sampler) run(ctx context.Context) {
	s.tick(ctx)
	t := time.NewTicker(time.Duration(s.cfg.SampleInterval) * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func trimBefore[T any](list []T, cutoff int64, ts func(T) int64) []T {
	i := 0
	for i < len(list) && ts(list[i]) < cutoff {
		i++
	}
	return list[i:]
}

func (s *Sampler) tick(ctx context.Context) {
	now := time.Now()
	ncpu := runtime.NumCPU()
	first := s.lastAt.IsZero()
	dt := now.Sub(s.lastAt).Seconds()
	cutoff := now.Add(-historyWindow).Unix()

	cpu, err := readCPUTimes()
	if err != nil {
		log.Printf("cpu: %v", err)
	}
	nets := readNetDev()
	dio, ndisks := readDiskIO()
	mem := readMem()
	psi := readPSI("/proc/pressure/%s")
	host := readHostInfo(now.Unix())
	socks := readSockets()
	users := readUsers()
	subs := readSubUIDs()
	sites, sitesErr := discoverSites(s.cfg, socks, users)
	seen := map[string]bool{}
	for _, st := range sites {
		if st.Kind == "worker" {
			s.workers[st.Slug], seen[st.Slug] = st, true
		}
	}
	for slug, w := range s.workers {
		if !seen[slug] {
			sites = append(sites, w) // service arrêté : son cgroup a disparu
		}
	}
	procs, nextProcs := scanProcs(s.lastProcs, dt, ncpu)
	host.Procs = len(procs)

	// Health checks et état des services une itération sur 3 (~15 s).
	if s.tickCount%3 == 0 {
		s.health = checkAllHealth(ctx, s.client, sites, s.cfg.HealthPath)
		s.units = unitStatuses(ctx, s.cfg.SystemUnits)
	}
	healthFresh := s.tickCount%3 == 0
	s.tickCount++

	// Listes jamais nulles : le JSON doit toujours contenir [] (l'UI itère dessus).
	snap := Snapshot{Host: host, Mem: mem, PSI: psi, Units: s.units, UpdatedAt: now.Unix(), SampleInterval: s.cfg.SampleInterval,
		Sites: []SiteStatus{}, Disks: []DiskInfo{}, Alerts: []Alert{}, Net: NetRates{Ifaces: []IfaceStats{}}}
	if snap.Units == nil {
		snap.Units = []UnitStatus{}
	}
	if sitesErr != nil {
		snap.SitesErr = sitesErr.Error()
	}
	if !first {
		snap.CPU = cpuDelta(s.lastCPU, cpu)
	}

	// Réseau par interface.
	for name, c := range nets {
		st := IfaceStats{Name: name, RxTotal: c.rx, TxTotal: c.tx}
		if old, ok := s.lastNet[name]; ok && dt > 0 && c.rx >= old.rx && c.tx >= old.tx {
			st.RxBps = float64(c.rx-old.rx) / dt
			st.TxBps = float64(c.tx-old.tx) / dt
		}
		snap.Net.RxBps += st.RxBps
		snap.Net.TxBps += st.TxBps
		snap.Net.Ifaces = append(snap.Net.Ifaces, st)
	}
	sort.Slice(snap.Net.Ifaces, func(i, j int) bool {
		return snap.Net.Ifaces[i].RxTotal+snap.Net.Ifaces[i].TxTotal > snap.Net.Ifaces[j].RxTotal+snap.Net.Ifaces[j].TxTotal
	})

	// I/O disque.
	snap.DiskIO.Disks = ndisks
	if !first && dt > 0 && dio.readB >= s.lastDisk.readB && dio.writeB >= s.lastDisk.writeB {
		snap.DiskIO.ReadBps = float64(dio.readB-s.lastDisk.readB) / dt
		snap.DiskIO.WriteBps = float64(dio.writeB-s.lastDisk.writeB) / dt
		if ndisks > 0 && dio.busyMs >= s.lastDisk.busyMs {
			snap.DiskIO.Util = min(100, 100*float64(dio.busyMs-s.lastDisk.busyMs)/(dt*1000)/float64(ndisks))
		}
	}
	for _, p := range s.cfg.DiskPaths {
		if d, err := readDisk(p); err == nil {
			snap.Disks = append(snap.Disks, d)
		}
	}

	// Sockets : compteurs globaux + connexions par port loopback (côté serveur cloudflared -> site).
	listening := map[int]bool{}
	conns := map[int]int{}
	for _, k := range socks {
		switch k.State {
		case "LISTEN":
			snap.TCP.Listen++
			if k.LocalIP.IsLoopback() {
				listening[k.LocalPort] = true
			}
		case "TIME_WAIT":
			snap.TCP.TimeWait++
		case "ESTABLISHED":
			snap.TCP.Established++
			if k.LocalPort == s.cfg.SSHPort {
				snap.TCP.SSH++
			}
			if k.LocalIP.IsLoopback() {
				conns[k.LocalPort]++
			}
		}
	}

	procStart := make(map[int]uint64, len(nextProcs))
	for pid, p := range nextProcs {
		procStart[pid] = p.start
	}

	point := Point{
		T: now.Unix(), CPU: snap.CPU.Total, Steal: snap.CPU.Steal, IOWait: snap.CPU.IOWait, Load1: host.Load[0],
		RxBps: snap.Net.RxBps, TxBps: snap.Net.TxBps, ReadBps: snap.DiskIO.ReadBps, WriteBps: snap.DiskIO.WriteBps,
		PSICPU: psi.CPU.Avg10, PSIMem: psi.Memory.Avg10, PSIIO: psi.IO.Avg10, Sites: map[string]SitePoint{},
	}
	if mem.Total > 0 {
		point.Mem = 100 * float64(mem.Used) / float64(mem.Total)
	}

	siteSlugs := map[string]bool{}
	newSiteCPU := map[string]uint64{}
	newHealthHist := map[string][]HealthPoint{}
	s.mu.RLock()
	for k, v := range s.healthHist {
		newHealthHist[k] = v
	}
	s.mu.RUnlock()

	for _, site := range sites {
		siteSlugs[site.Slug] = true
		st := SiteStatus{Site: site}
		if site.Kind == "site" {
			st.Listening, st.Health, st.Connections = listening[site.Port], s.health[site.Port], conns[site.Port]
			st.Running = st.Listening
		}

		hist := newHealthHist[site.Slug]
		if healthFresh && st.Health.CheckedAt > 0 {
			hist = append(hist, HealthPoint{T: st.Health.CheckedAt, OK: st.Health.OK, Lat: st.Health.LatencyMs})
		}
		hist = trimBefore(hist, cutoff, func(h HealthPoint) int64 { return h.T })
		newHealthHist[site.Slug] = hist
		st.Checks = len(hist)
		st.Availability, st.Failures, st.LatP50, st.LatP95, st.LastIncident = healthSummary(hist)

		if dir := cgroupDir(site); dir != "" {
			st.CgroupFound = true
			st.MemBytes, _ = readUintFile(dir + "/memory.current")
			st.MemPeak, _ = readUintFile(dir + "/memory.peak")
			st.MemLimit = memLimit(dir)
			st.OOMKills = readOOMKills(dir)
			st.PSI = readPSI(dir + "/%s.pressure")
			if p, ok := readUintFile(dir + "/pids.current"); ok {
				st.Pids = int(p)
			}
			if site.Kind == "worker" {
				st.Running = st.Pids > 0
			}
			if usage, ok := readCPUUsageUsec(dir); ok {
				newSiteCPU[site.Slug] = usage
				if prev, ok := s.lastSiteCPU[site.Slug]; ok && dt > 0 && usage >= prev {
					st.CPUPct = 100 * float64(usage-prev) / (dt * 1e6 * float64(ncpu))
				}
			}
			// Démarrage = processus le plus ancien du service ; s'il change, le service a redémarré.
			var oldest uint64
			for _, pid := range cgroupPIDs(dir) {
				if start, ok := procStart[pid]; ok && (oldest == 0 || start < oldest) {
					oldest = start
				}
			}
			if oldest > 0 {
				st.StartedAt = host.BootTime + int64(oldest/clkTck)
				if prev := s.siteStart[site.Slug]; prev != 0 && st.StartedAt > prev+2 {
					s.restarts[site.Slug] = append(s.restarts[site.Slug], st.StartedAt)
				}
				s.siteStart[site.Slug] = st.StartedAt
			}
		}
		s.restarts[site.Slug] = trimBefore(s.restarts[site.Slug], now.Add(-24*time.Hour).Unix(), func(t int64) int64 { return t })
		for _, t := range s.restarts[site.Slug] {
			if t >= cutoff {
				st.Restarts1h++
			}
			st.LastRestart = t
		}
		point.Sites[site.Slug] = SitePoint{Conns: st.Connections, CPU: st.CPUPct, Mem: st.MemBytes}
		snap.Sites = append(snap.Sites, st)
	}

	snap.TopCPU = topProcs(procs, 12, func(a, b procRaw) bool { return a.cpuPct > b.cpuPct }, host.BootTime, users, subs, siteSlugs)
	snap.TopMem = topProcs(procs, 12, func(a, b procRaw) bool { return a.rss > b.rss }, host.BootTime, users, subs, siteSlugs)

	// Alertes : on conserve la date de première détection tant qu'elles restent actives.
	alerts := computeAlerts(&snap)
	if s.extraAlerts != nil {
		alerts = append(alerts, s.extraAlerts()...)
	}
	since := map[string]int64{}
	for i := range alerts {
		t, ok := s.alertSince[alerts[i].Key]
		if !ok {
			t = now.Unix()
		}
		alerts[i].Since, since[alerts[i].Key] = t, t
	}
	s.alertSince = since
	if alerts != nil {
		snap.Alerts = alerts
	}

	s.lastCPU, s.lastNet, s.lastDisk, s.lastProcs, s.lastSiteCPU, s.lastAt = cpu, nets, dio, nextProcs, newSiteCPU, now

	s.mu.Lock()
	defer s.mu.Unlock()
	if !first {
		s.history = trimBefore(append(s.history, point), cutoff, func(p Point) int64 { return p.T })
	}
	s.healthHist = newHealthHist
	s.snap = snap
}

// snapshot renvoie une copie ; l'historique n'est inclus que si demandé.
func (s *Sampler) snapshot(withHistory bool) Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	snap := s.snap
	snap.Sites = append(make([]SiteStatus, 0, len(s.snap.Sites)), s.snap.Sites...)
	if withHistory {
		snap.History = append(make([]Point, 0, len(s.history)), s.history...)
		for i := range snap.Sites {
			snap.Sites[i].HealthHist = s.healthHist[snap.Sites[i].Slug]
		}
	}
	return snap
}

// siteBySlug sert au routage des logs (slug -> UID).
func (s *Sampler) siteBySlug(slug string) (SiteStatus, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, st := range s.snap.Sites {
		if st.Slug == slug {
			return st, true
		}
	}
	return SiteStatus{}, false
}

// domains renvoie les domaines publics de tous les sites (pour le mode démo Cloudflare).
func (s *Sampler) domains() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []string
	for _, st := range s.snap.Sites {
		out = append(out, st.Domains...)
	}
	return out
}

func (s *Sampler) portLabels() map[int]string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	labels := map[int]string{s.cfg.SSHPort: "SSH"}
	for _, st := range s.snap.Sites {
		labels[st.Port] = st.Slug
	}
	return labels
}
