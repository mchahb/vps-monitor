package main

import (
	"fmt"
	"sort"
	"strings"
)

// Alert : problème actif, recalculé à chaque échantillon à partir de l'état courant.
type Alert struct {
	Key    string `json:"key"`
	Level  string `json:"level"` // critical | warning | info
	Title  string `json:"title"`
	Detail string `json:"detail"`
	Since  int64  `json:"since"`            // première détection (conservée tant que l'alerte reste active)
	Target string `json:"target,omitempty"` // lien UI : "site:slug", "unit:nom", "tab:overview"
}

const (
	diskWarnPct     = 85.0
	diskCritPct     = 95.0
	memAvailWarnPct = 10.0
	memAvailCritPct = 5.0
	swapWarnPct     = 50.0
	stealWarnPct    = 10.0
	psiMemWarn      = 10.0 // % du temps avec des tâches bloquées en attente de mémoire (avg60)
	psiCPUWarn      = 40.0
	psiIOWarn       = 25.0
	siteMemWarnPct  = 85.0
	availWarnPct    = 99.0
	fdWarnPct       = 80.0
)

func fmtBytesGo(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d o", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return strings.Replace(fmt.Sprintf("%.1f %co", float64(b)/float64(div), "KMGT"[exp]), ".", ",", 1)
}

func computeAlerts(s *Snapshot) []Alert {
	var out []Alert
	add := func(level, key, title, detail, target string) {
		out = append(out, Alert{Key: key, Level: level, Title: title, Detail: detail, Target: target})
	}

	for _, st := range s.Sites {
		target := "site:" + st.Slug
		switch {
		case st.Kind == "worker" && !st.Running:
			add("critical", "worker-down:"+st.Slug, fmt.Sprintf("Service %s arrêté", st.Slug),
				fmt.Sprintf("Aucun processus dans %s (%s).", st.Unit, st.User), target)
		case st.Kind == "worker":
		case !st.Listening:
			add("critical", "site-down:"+st.Slug, fmt.Sprintf("Site %s arrêté", st.Slug),
				fmt.Sprintf("Rien n'écoute sur 127.0.0.1:%d — cloudflared renvoie 502 aux visiteurs.", st.Port), target)
		case st.Health.CheckedAt > 0 && !st.Health.OK:
			detail := st.Health.Error
			if st.Health.Status != 0 {
				detail = fmt.Sprintf("/api/health a répondu HTTP %d", st.Health.Status)
			}
			add("critical", "site-health:"+st.Slug, fmt.Sprintf("Health check de %s en échec", st.Slug), detail, target)
		}
		if st.Kind == "site" && st.Listening && st.Availability >= 0 && st.Availability < availWarnPct && st.Checks >= 4 {
			add("warning", "site-avail:"+st.Slug, fmt.Sprintf("Disponibilité de %s : %.1f %%", st.Slug, st.Availability),
				fmt.Sprintf("%d health check(s) en échec sur %d dans la dernière heure.", st.Failures, st.Checks), target)
		}
		if st.OOMKills > 0 {
			add("warning", "site-oom:"+st.Slug, fmt.Sprintf("%s : %d OOM kill(s)", st.Slug, st.OOMKills),
				"Le conteneur a dépassé sa limite mémoire depuis le démarrage du service (memory.events).", target)
		}
		if st.MemLimit > 0 && float64(st.MemBytes) > siteMemWarnPct/100*float64(st.MemLimit) {
			add("warning", "site-mem:"+st.Slug, fmt.Sprintf("%s proche de sa limite mémoire", st.Slug),
				fmt.Sprintf("%s / %s", fmtBytesGo(st.MemBytes), fmtBytesGo(st.MemLimit)), target)
		}
		if st.Restarts1h > 0 {
			add("warning", "site-restart:"+st.Slug, fmt.Sprintf("%s a redémarré %d fois (1 h)", st.Slug, st.Restarts1h),
				"Crash, kill par le health check (HealthOnFailure=kill) ou déploiement.", target)
		}
	}

	for _, d := range s.Disks {
		if d.Pct >= diskCritPct {
			add("critical", "disk:"+d.Path, fmt.Sprintf("Disque %s plein à %.0f %%", d.Path, d.Pct), fmtBytesGo(d.Avail)+" disponibles.", "tab:overview")
		} else if d.Pct >= diskWarnPct {
			add("warning", "disk:"+d.Path, fmt.Sprintf("Disque %s rempli à %.0f %%", d.Path, d.Pct), fmtBytesGo(d.Avail)+" disponibles.", "tab:overview")
		}
		if d.InodesTotal > 0 && float64(d.InodesUsed) > diskWarnPct/100*float64(d.InodesTotal) {
			add("warning", "inodes:"+d.Path, fmt.Sprintf("Inodes de %s presque épuisés", d.Path),
				fmt.Sprintf("%d / %d utilisés.", d.InodesUsed, d.InodesTotal), "tab:overview")
		}
	}

	if m := s.Mem; m.Total > 0 {
		availPct := 100 * float64(m.Available) / float64(m.Total)
		if availPct < memAvailCritPct {
			add("critical", "mem", "Mémoire quasi épuisée", fmt.Sprintf("%s disponibles (%.1f %%).", fmtBytesGo(m.Available), availPct), "tab:overview")
		} else if availPct < memAvailWarnPct {
			add("warning", "mem", "Mémoire faible", fmt.Sprintf("%s disponibles (%.1f %%).", fmtBytesGo(m.Available), availPct), "tab:overview")
		}
		if m.SwapTotal > 0 && float64(m.SwapUsed) > swapWarnPct/100*float64(m.SwapTotal) {
			add("warning", "swap", "Swap utilisé à plus de 50 %", fmtBytesGo(m.SwapUsed)+" en swap.", "tab:overview")
		}
	}
	if s.CPU.Steal >= stealWarnPct {
		add("warning", "steal", fmt.Sprintf("CPU steal à %.0f %%", s.CPU.Steal),
			"L'hyperviseur donne le CPU à d'autres VM : performances dégradées côté hébergeur.", "tab:overview")
	}
	if s.PSI.Memory.Avg60 >= psiMemWarn {
		add("warning", "psi-mem", "Pression mémoire", fmt.Sprintf("Tâches bloquées en attente de mémoire %.1f %% du temps (60 s).", s.PSI.Memory.Avg60), "tab:overview")
	}
	if s.PSI.CPU.Avg60 >= psiCPUWarn {
		add("warning", "psi-cpu", "Saturation CPU", fmt.Sprintf("Tâches en attente de CPU %.1f %% du temps (60 s).", s.PSI.CPU.Avg60), "tab:overview")
	}
	if s.PSI.IO.Avg60 >= psiIOWarn {
		add("warning", "psi-io", "Saturation disque", fmt.Sprintf("Tâches en attente d'I/O %.1f %% du temps (60 s).", s.PSI.IO.Avg60), "tab:overview")
	}
	if h := s.Host; h.FDMax > 0 && float64(h.FDOpen) > fdWarnPct/100*float64(h.FDMax) {
		add("warning", "fd", "Descripteurs de fichiers presque épuisés", fmt.Sprintf("%d / %d.", h.FDOpen, h.FDMax), "tab:overview")
	}
	for _, u := range s.Units {
		switch u.Active {
		case "failed":
			add("critical", "unit:"+u.Name, fmt.Sprintf("Service %s en échec", u.Name), "systemctl status "+u.Name, "unit:"+u.Name)
		case "inactive", "deactivating":
			add("warning", "unit:"+u.Name, fmt.Sprintf("Service %s arrêté", u.Name), "Unité chargée mais inactive.", "unit:"+u.Name)
		}
	}
	if s.Host.RebootRequired {
		detail := "Mise à jour appliquée par unattended-upgrades en attente de redémarrage."
		if len(s.Host.RebootPkgs) > 0 {
			detail = "Paquets : " + strings.Join(s.Host.RebootPkgs, ", ")
		}
		add("info", "reboot", "Redémarrage requis", detail, "tab:overview")
	}

	rank := map[string]int{"critical": 0, "warning": 1, "info": 2}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Level] < rank[out[j].Level] })
	return out
}
