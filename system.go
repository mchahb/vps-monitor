package main

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

// ---------- CPU ----------

// cpuTimes reprend la ligne "cpu" de /proc/stat (en ticks).
type cpuTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal uint64
}

func (c cpuTimes) total() uint64 {
	return c.user + c.nice + c.system + c.idle + c.iowait + c.irq + c.softirq + c.steal
}

func readCPUTimes() (cpuTimes, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTimes{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan()
	fs := strings.Fields(sc.Text()) // cpu user nice system idle iowait irq softirq steal guest guest_nice
	v := make([]uint64, 8)
	for i := 0; i < 8 && i+1 < len(fs); i++ {
		v[i], _ = strconv.ParseUint(fs[i+1], 10, 64)
	}
	return cpuTimes{v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]}, nil
}

// CPUBreakdown : répartition en % de la capacité totale sur l'intervalle.
type CPUBreakdown struct {
	Total  float64 `json:"total"`
	User   float64 `json:"user"`
	System float64 `json:"system"`
	IOWait float64 `json:"iowait"`
	Steal  float64 `json:"steal"`
	IRQ    float64 `json:"irq"`
}

func cpuDelta(prev, cur cpuTimes) CPUBreakdown {
	dt := float64(cur.total() - prev.total())
	if cur.total() <= prev.total() {
		return CPUBreakdown{}
	}
	p := func(a, b uint64) float64 {
		if a < b {
			return 0
		}
		return 100 * float64(a-b) / dt
	}
	b := CPUBreakdown{
		User:   p(cur.user+cur.nice, prev.user+prev.nice),
		System: p(cur.system, prev.system),
		IOWait: p(cur.iowait, prev.iowait),
		Steal:  p(cur.steal, prev.steal),
		IRQ:    p(cur.irq+cur.softirq, prev.irq+prev.softirq),
	}
	// iowait est du temps idle (en attente d'I/O) : il n'entre pas dans l'occupation CPU.
	b.Total = b.User + b.System + b.Steal + b.IRQ
	return b
}

// ---------- Mémoire ----------

type MemInfo struct {
	Total     uint64 `json:"total"`
	Available uint64 `json:"available"`
	Used      uint64 `json:"used"`    // Total - Available (comme `free`)
	Free      uint64 `json:"free"`    // jamais utilisée
	Cache     uint64 `json:"cache"`   // page cache + slab récupérable
	Buffers   uint64 `json:"buffers"` // buffers bloc
	Shmem     uint64 `json:"shmem"`
	SwapTotal uint64 `json:"swapTotal"`
	SwapUsed  uint64 `json:"swapUsed"`
}

func readMem() MemInfo {
	vals := map[string]uint64{}
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return MemInfo{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		if fs := strings.Fields(rest); len(fs) > 0 {
			n, _ := strconv.ParseUint(fs[0], 10, 64)
			vals[k] = n * 1024
		}
	}
	m := MemInfo{
		Total: vals["MemTotal"], Available: vals["MemAvailable"], Free: vals["MemFree"],
		Cache: vals["Cached"] + vals["SReclaimable"], Buffers: vals["Buffers"], Shmem: vals["Shmem"],
		SwapTotal: vals["SwapTotal"], SwapUsed: vals["SwapTotal"] - vals["SwapFree"],
	}
	m.Used = m.Total - m.Available
	return m
}

// ---------- Disques ----------

type DiskInfo struct {
	Path        string  `json:"path"`
	Size        uint64  `json:"size"` // taille du système de fichiers (colonne Size de df)
	Used        uint64  `json:"used"`
	Avail       uint64  `json:"avail"` // disponible pour un non-root
	Pct         float64 `json:"pct"`   // comme df : used / (used + avail)
	InodesTotal uint64  `json:"inodesTotal"`
	InodesUsed  uint64  `json:"inodesUsed"`
}

func readDisk(path string) (DiskInfo, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskInfo{}, err
	}
	bs := uint64(st.Bsize)
	d := DiskInfo{
		Path: path, Size: st.Blocks * bs, Used: (st.Blocks - st.Bfree) * bs, Avail: st.Bavail * bs,
		InodesTotal: st.Files, InodesUsed: st.Files - st.Ffree,
	}
	if d.Used+d.Avail > 0 {
		d.Pct = 100 * float64(d.Used) / float64(d.Used+d.Avail)
	}
	return d, nil
}

type diskIO struct{ readB, writeB, busyMs uint64 }

// readDiskIO additionne l'activité des disques physiques (pas les partitions,
// ni loop/ram/zram/dm-* qui doubleraient les compteurs).
func readDiskIO() (diskIO, int) {
	whole := map[string]bool{}
	entries, _ := os.ReadDir("/sys/block")
	for _, e := range entries {
		n := e.Name()
		if strings.HasPrefix(n, "loop") || strings.HasPrefix(n, "ram") || strings.HasPrefix(n, "zram") ||
			strings.HasPrefix(n, "dm-") || strings.HasPrefix(n, "sr") || strings.HasPrefix(n, "md") {
			continue
		}
		whole[n] = true
	}
	var io diskIO
	f, err := os.Open("/proc/diskstats")
	if err != nil {
		return io, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 13 || !whole[fs[2]] {
			continue
		}
		rs, _ := strconv.ParseUint(fs[5], 10, 64)
		ws, _ := strconv.ParseUint(fs[9], 10, 64)
		busy, _ := strconv.ParseUint(fs[12], 10, 64)
		io.readB += rs * 512
		io.writeB += ws * 512
		io.busyMs += busy
	}
	return io, len(whole)
}

// ---------- Réseau ----------

type netCounters struct{ rx, tx uint64 }

type IfaceStats struct {
	Name    string  `json:"name"`
	RxBps   float64 `json:"rxBps"`
	TxBps   float64 `json:"txBps"`
	RxTotal uint64  `json:"rxTotal"`
	TxTotal uint64  `json:"txTotal"`
}

// readNetDev renvoie les compteurs par interface (hors loopback).
func readNetDev() map[string]netCounters {
	out := map[string]netCounters{}
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		iface, rest, ok := strings.Cut(sc.Text(), ":")
		iface = strings.TrimSpace(iface)
		if !ok || iface == "lo" {
			continue
		}
		fs := strings.Fields(rest)
		if len(fs) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(fs[0], 10, 64)
		tx, _ := strconv.ParseUint(fs[8], 10, 64)
		out[iface] = netCounters{rx, tx}
	}
	return out
}

// ---------- Pression (PSI) ----------

// Pressure : % du temps où au moins une tâche a été bloquée faute de ressource
// ("some"), moyenne glissante 10 s et 60 s. C'est l'indicateur de saturation réelle.
type Pressure struct {
	Avg10 float64 `json:"avg10"`
	Avg60 float64 `json:"avg60"`
}

type PSI struct {
	CPU    Pressure `json:"cpu"`
	Memory Pressure `json:"memory"`
	IO     Pressure `json:"io"`
}

func readPressureFile(path string) Pressure {
	var p Pressure
	for _, line := range strings.Split(readFirstLine(path), " ") {
		if v, ok := strings.CutPrefix(line, "avg10="); ok {
			p.Avg10, _ = strconv.ParseFloat(v, 64)
		} else if v, ok := strings.CutPrefix(line, "avg60="); ok {
			p.Avg60, _ = strconv.ParseFloat(v, 64)
		}
	}
	return p
}

// readPSI lit les trois ressources ; pathFmt vaut "/proc/pressure/%s" (système)
// ou "<cgroup>/%s.pressure" (un site).
func readPSI(pathFmt string) PSI {
	return PSI{
		CPU:    readPressureFile(fmt.Sprintf(pathFmt, "cpu")),
		Memory: readPressureFile(fmt.Sprintf(pathFmt, "memory")),
		IO:     readPressureFile(fmt.Sprintf(pathFmt, "io")),
	}
}

// ---------- Hôte ----------

func readFirstLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line)
}

type HostInfo struct {
	Hostname       string     `json:"hostname"`
	OS             string     `json:"os"`
	Kernel         string     `json:"kernel"`
	Arch           string     `json:"arch"`
	CPUModel       string     `json:"cpuModel"`
	Cores          int        `json:"cores"`
	UptimeS        float64    `json:"uptimeSeconds"`
	BootTime       int64      `json:"bootTime"`
	Load           [3]float64 `json:"load"`
	Threads        int        `json:"threads"`
	Procs          int        `json:"procs"`
	RunningThreads int        `json:"runningThreads"`
	FDOpen         uint64     `json:"fdOpen"`
	FDMax          uint64     `json:"fdMax"`
	RebootRequired bool       `json:"rebootRequired"`
	RebootPkgs     []string   `json:"rebootPkgs,omitempty"`
}

var cpuModel = func() string {
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), ":"); ok && strings.TrimSpace(k) == "model name" {
			return strings.Join(strings.Fields(v), " ")
		}
	}
	return ""
}()

func readHostInfo(nowUnix int64) HostInfo {
	h := HostInfo{Cores: runtime.NumCPU(), Arch: runtime.GOARCH, CPUModel: cpuModel}
	h.Hostname, _ = os.Hostname()
	h.Kernel = readFirstLine("/proc/sys/kernel/osrelease")
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
				h.OS = strings.Trim(v, `"`)
			}
		}
	}
	if fs := strings.Fields(readFirstLine("/proc/uptime")); len(fs) > 0 {
		h.UptimeS, _ = strconv.ParseFloat(fs[0], 64)
		h.BootTime = nowUnix - int64(h.UptimeS)
	}
	if fs := strings.Fields(readFirstLine("/proc/loadavg")); len(fs) >= 4 {
		for i := 0; i < 3; i++ {
			h.Load[i], _ = strconv.ParseFloat(fs[i], 64)
		}
		// 4e champ = "entités ordonnançables en cours / total" : ce sont des threads, pas des processus.
		if run, total, ok := strings.Cut(fs[3], "/"); ok {
			h.RunningThreads, _ = strconv.Atoi(run)
			h.Threads, _ = strconv.Atoi(total)
		}
	}
	if fs := strings.Fields(readFirstLine("/proc/sys/fs/file-nr")); len(fs) == 3 {
		h.FDOpen, _ = strconv.ParseUint(fs[0], 10, 64)
		h.FDMax, _ = strconv.ParseUint(fs[2], 10, 64)
	}
	// Posé par unattended-upgrades / apt quand un paquet (noyau, libc…) exige un reboot.
	if _, err := os.Stat("/var/run/reboot-required"); err == nil {
		h.RebootRequired = true
		if b, err := os.ReadFile("/var/run/reboot-required.pkgs"); err == nil {
			h.RebootPkgs = strings.Fields(string(b))
		}
	}
	return h
}
