package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type LogEntry struct {
	T        int64  `json:"t"` // millisecondes epoch
	Priority int    `json:"priority"`
	Ident    string `json:"ident"`
	Unit     string `json:"unit,omitempty"`
	Message  string `json:"message"`
}

// journalArgs traduit une source (whitelist) en filtres journalctl. Aucune entrée
// utilisateur ne part brute dans la ligne de commande.
func (a *App) journalArgs(source, priority string) ([]string, error) {
	var args []string
	switch {
	case source == "" || source == "all":
	case source == "kernel":
		args = append(args, "-k")
	case strings.HasPrefix(source, "site:"):
		st, ok := a.sampler.siteBySlug(strings.TrimPrefix(source, "site:"))
		if !ok || st.UID < 0 {
			return nil, fmt.Errorf("site inconnu")
		}
		// Sortie du conteneur (conmon vit dans SLUG.service) OU messages du gestionnaire
		// systemd --user sur cette unité (démarrages, arrêts, kills du health check).
		uid, unit := "_UID="+strconv.Itoa(st.UID), st.Unit
		args = append(args, uid, "_SYSTEMD_USER_UNIT="+unit, "+", uid, "USER_UNIT="+unit)
	case strings.HasPrefix(source, "siteuser:"):
		st, ok := a.sampler.siteBySlug(strings.TrimPrefix(source, "siteuser:"))
		if !ok || st.UID < 0 {
			return nil, fmt.Errorf("site inconnu")
		}
		// Tout ce qui tourne sous app-SLUG (déploiements CI, podman pull, sessions…).
		args = append(args, "_UID="+strconv.Itoa(st.UID))
	case strings.HasPrefix(source, "unit:"):
		unit := strings.TrimPrefix(source, "unit:")
		if !contains(a.cfg.SystemUnits, unit) {
			return nil, fmt.Errorf("unité non autorisée")
		}
		args = append(args, "-u", unit)
	default:
		return nil, fmt.Errorf("source invalide")
	}
	if priority != "" {
		p, err := strconv.Atoi(priority)
		if err != nil || p < 0 || p > 7 {
			return nil, fmt.Errorf("priorité invalide")
		}
		args = append(args, "-p", strconv.Itoa(p))
	}
	return args, nil
}

// journalField gère MESSAGE qui peut être une chaîne ou un tableau d'octets (contenu non-UTF-8).
func journalField(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var ints []int
	if json.Unmarshal(raw, &ints) == nil {
		b := make([]byte, len(ints))
		for i, v := range ints {
			b[i] = byte(v)
		}
		return strings.ToValidUTF8(string(b), "�")
	}
	return string(raw)
}

func parseJournalLine(line []byte) (LogEntry, bool) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return LogEntry{}, false
	}
	e := LogEntry{Message: journalField(m["MESSAGE"]), Priority: 6}
	if us, err := strconv.ParseInt(journalField(m["__REALTIME_TIMESTAMP"]), 10, 64); err == nil {
		e.T = us / 1000
	}
	if p, err := strconv.Atoi(journalField(m["PRIORITY"])); err == nil {
		e.Priority = p
	}
	for _, k := range []string{"CONTAINER_NAME", "SYSLOG_IDENTIFIER", "_COMM"} {
		if v := journalField(m[k]); v != "" {
			e.Ident = v
			break
		}
	}
	for _, k := range []string{"_SYSTEMD_USER_UNIT", "_SYSTEMD_UNIT"} {
		if v := journalField(m[k]); v != "" {
			e.Unit = v
			break
		}
	}
	return e, true
}

func (a *App) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args, err := a.journalArgs(q.Get("source"), q.Get("priority"))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	n := 200
	if v, err := strconv.Atoi(q.Get("n")); err == nil && v > 0 && v <= 2000 {
		n = v
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cmdArgs := append([]string{"--no-pager", "-o", "json", "-n", strconv.Itoa(n)}, args...)
	out, err := exec.CommandContext(ctx, "journalctl", cmdArgs...).Output()
	if err != nil && len(out) == 0 {
		httpError(w, http.StatusInternalServerError, "journalctl: "+err.Error())
		return
	}
	entries := make([]LogEntry, 0, n)
	for _, line := range strings.Split(string(out), "\n") {
		if e, ok := parseJournalLine([]byte(line)); ok {
			entries = append(entries, e)
		}
	}
	writeJSON(w, entries)
}

// handleLogStream suit le journal en direct (Server-Sent Events).
func (a *App) handleLogStream(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	args, err := a.journalArgs(q.Get("source"), q.Get("priority"))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	select {
	case a.streamSlots <- struct{}{}:
		defer func() { <-a.streamSlots }()
	default:
		httpError(w, http.StatusTooManyRequests, "trop de flux de logs ouverts")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpError(w, http.StatusInternalServerError, "streaming non supporté")
		return
	}
	ctx := r.Context()
	cmd := exec.CommandContext(ctx, "journalctl", append([]string{"--no-pager", "-o", "json", "-f", "-n", "0"}, args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := cmd.Start(); err != nil {
		httpError(w, http.StatusInternalServerError, "journalctl: "+err.Error())
		return
	}
	defer cmd.Wait()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": ok\n\n")
	flusher.Flush()

	lines := make(chan LogEntry, 64)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			if e, ok := parseJournalLine(sc.Bytes()); ok {
				select {
				case lines <- e:
				case <-ctx.Done():
					return
				}
			}
		}
	}()

	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case e, ok := <-lines:
			if !ok {
				return
			}
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}
