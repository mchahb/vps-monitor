package main

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// USER_HZ : les temps de /proc/[pid]/stat sont en 1/100 s sur Linux (x86, arm).
const clkTck = 100

type procSample struct {
	ticks uint64 // utime + stime
	start uint64 // starttime (ticks depuis le boot) — détecte la réutilisation de PID
}

type procRaw struct {
	pid     int
	comm    string
	ticks   uint64
	start   uint64
	rss     uint64
	threads int
	uid     int
	cpuPct  float64
}

// ProcInfo : on n'expose que le nom du binaire (comm), jamais la ligne de commande,
// qui peut contenir des secrets passés en argument.
type ProcInfo struct {
	PID       int     `json:"pid"`
	Name      string  `json:"name"`
	User      string  `json:"user"`
	CPUPct    float64 `json:"cpuPct"` // % de la capacité totale de la machine
	RSS       uint64  `json:"rss"`
	Threads   int     `json:"threads"`
	StartedAt int64   `json:"startedAt"`
	Unit      string  `json:"unit"`
	Site      string  `json:"site,omitempty"`
}

var pageSize = uint64(os.Getpagesize())

func readProcStat(pid int) (procRaw, bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return procRaw{}, false
	}
	s := string(b)
	open, closeIdx := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || closeIdx < open || closeIdx+2 > len(s) {
		return procRaw{}, false
	}
	fs := strings.Fields(s[closeIdx+2:]) // fs[0] = champ 3 (state)
	if len(fs) < 22 {
		return procRaw{}, false
	}
	num := func(i int) uint64 { n, _ := strconv.ParseUint(fs[i], 10, 64); return n }
	p := procRaw{
		pid: pid, comm: s[open+1 : closeIdx],
		ticks: num(11) + num(12), threads: int(num(17)), start: num(19), rss: num(21) * pageSize,
		uid: -1,
	}
	if st, err := os.Stat("/proc/" + strconv.Itoa(pid)); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			p.uid = int(sys.Uid)
		}
	}
	return p, true
}

// scanProcs lit tous les processus et calcule leur CPU depuis l'échantillon précédent.
func scanProcs(prev map[int]procSample, dt float64, ncpu int) ([]procRaw, map[int]procSample) {
	entries, _ := os.ReadDir("/proc")
	out := make([]procRaw, 0, len(entries))
	next := make(map[int]procSample, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		p, ok := readProcStat(pid)
		if !ok {
			continue
		}
		if old, ok := prev[pid]; ok && old.start == p.start && p.ticks >= old.ticks && dt > 0 {
			p.cpuPct = 100 * float64(p.ticks-old.ticks) / clkTck / dt / float64(ncpu)
		}
		next[pid] = procSample{ticks: p.ticks, start: p.start}
		out = append(out, p)
	}
	return out, next
}

var userAppUnitRe = regexp.MustCompile(`/user@\d+\.service/app\.slice/([^/]+)\.service`)

// unitOf rattache un processus à son unité systemd (et à un site si c'est un service Quadlet).
func unitOf(pid int, siteSlugs map[string]bool) (unit, site string) {
	line := readFirstLine("/proc/" + strconv.Itoa(pid) + "/cgroup") // cgroup v2 : "0::/chemin"
	_, path, ok := strings.Cut(line, "::")
	if !ok {
		return "", ""
	}
	if m := userAppUnitRe.FindStringSubmatch(path); m != nil {
		if siteSlugs[m[1]] {
			return m[1] + ".service", m[1]
		}
		return m[1] + ".service", ""
	}
	for _, part := range strings.Split(path, "/") {
		if strings.HasSuffix(part, ".service") || strings.HasSuffix(part, ".scope") {
			unit = part
		}
	}
	return unit, ""
}

// subUIDRange : plage /etc/subuid d'un utilisateur rootless. Un processus DANS un
// conteneur a un UID remappé dans cette plage, absent de /etc/passwd.
type subUIDRange struct {
	owner      string
	start, end int
}

func readSubUIDs() []subUIDRange {
	f, err := os.Open("/etc/subuid")
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []subUIDRange
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Split(strings.TrimSpace(sc.Text()), ":")
		if len(fs) != 3 {
			continue
		}
		start, err1 := strconv.Atoi(fs[1])
		n, err2 := strconv.Atoi(fs[2])
		if err1 == nil && err2 == nil {
			out = append(out, subUIDRange{fs[0], start, start + n})
		}
	}
	return out
}

func resolveUser(uid int, users map[int]string, subs []subUIDRange) string {
	if name, ok := users[uid]; ok {
		return name
	}
	for _, r := range subs {
		if uid >= r.start && uid < r.end {
			return r.owner + " (conteneur)"
		}
	}
	if uid < 0 {
		return "?"
	}
	return strconv.Itoa(uid)
}

func topProcs(all []procRaw, n int, less func(a, b procRaw) bool, bootTime int64,
	users map[int]string, subs []subUIDRange, siteSlugs map[string]bool) []ProcInfo {
	sorted := append([]procRaw(nil), all...)
	sort.Slice(sorted, func(i, j int) bool { return less(sorted[i], sorted[j]) })
	if len(sorted) > n {
		sorted = sorted[:n]
	}
	out := make([]ProcInfo, 0, len(sorted))
	for _, p := range sorted {
		unit, site := unitOf(p.pid, siteSlugs)
		out = append(out, ProcInfo{
			PID: p.pid, Name: p.comm, User: resolveUser(p.uid, users, subs), CPUPct: p.cpuPct,
			RSS: p.rss, Threads: p.threads, StartedAt: bootTime + int64(p.start/clkTck), Unit: unit, Site: site,
		})
	}
	return out
}

// cgroupPIDs liste récursivement les PID d'un cgroup (le conteneur vit dans un sous-cgroup).
func cgroupPIDs(dir string) []int {
	var pids []int
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			return nil
		}
		for _, l := range strings.Fields(string(b)) {
			if pid, err := strconv.Atoi(l); err == nil {
				pids = append(pids, pid)
			}
		}
		return nil
	})
	return pids
}
