package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	exportMaxLines = 100_000
	exportMaxSpan  = 31 * 24 * time.Hour
	exportTimeout  = 2 * time.Minute
)

var exportPresets = map[string]time.Duration{
	"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour,
	"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour,
}

// parseExportRange accepte un préréglage (range=24h) ou des bornes datetime-local
// (since=2026-09-29T13:00, until=…), interprétées dans le fuseau du serveur.
func parseExportRange(preset, since, until string, now time.Time) (time.Time, time.Time, error) {
	if since == "" && until == "" {
		if preset == "" {
			preset = "1h"
		}
		d, ok := exportPresets[preset]
		if !ok {
			return time.Time{}, time.Time{}, fmt.Errorf("période invalide")
		}
		return now.Add(-d), now, nil
	}
	parse := func(s string, def time.Time) (time.Time, error) {
		if s == "" {
			return def, nil
		}
		for _, layout := range []string{"2006-01-02T15:04", "2006-01-02T15:04:05"} {
			if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf("date invalide : %q", s)
	}
	from, err := parse(since, now.Add(-time.Hour))
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	to, err := parse(until, now)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if !to.After(from) {
		return time.Time{}, time.Time{}, fmt.Errorf("la fin doit être après le début")
	}
	if to.Sub(from) > exportMaxSpan {
		return time.Time{}, time.Time{}, fmt.Errorf("période limitée à 31 jours")
	}
	return from, to, nil
}

var unsafeFileChars = regexp.MustCompile(`[^a-z0-9._-]+`)

// exportFilename fabrique un nom de fichier sûr (pas d'injection d'en-tête HTTP).
func exportFilename(parts ...string) string {
	name := strings.ToLower(strings.Join(parts, "-"))
	name = unsafeFileChars.ReplaceAllString(name, "-")
	return strings.Trim(name, "-.")
}

func setDownloadHeaders(w http.ResponseWriter, contentType, filename string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
}

// csvSafe neutralise l'injection de formules à l'ouverture dans un tableur
// (cellule commençant par = + - @ ou tabulation/retour chariot) : préfixe « ' ».
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func priorityLabel(p int) string {
	switch {
	case p <= 3:
		return "ERR"
	case p == 4:
		return "WARN"
	case p == 7:
		return "DEBUG"
	default:
		return "INFO"
	}
}

// logWriter écrit les entrées dans un des trois formats d'export.
type logWriter interface {
	write(e LogEntry) error
	note(msg string) error
	flush() error
}

type txtWriter struct{ w *bufio.Writer }

func (t *txtWriter) write(e LogEntry) error {
	src := e.Ident
	if src == "" {
		src = e.Unit
	}
	_, err := fmt.Fprintf(t.w, "%s [%s] %s: %s\n", time.UnixMilli(e.T).Format(time.RFC3339), priorityLabel(e.Priority), src, e.Message)
	return err
}
func (t *txtWriter) note(msg string) error { _, err := fmt.Fprintf(t.w, "# %s\n", msg); return err }
func (t *txtWriter) flush() error          { return t.w.Flush() }

type csvWriter struct {
	w *bufio.Writer
	c *csv.Writer
}

func (c *csvWriter) write(e LogEntry) error {
	return c.c.Write([]string{
		time.UnixMilli(e.T).Format(time.RFC3339), strconv.Itoa(e.Priority), priorityLabel(e.Priority),
		csvSafe(e.Ident), csvSafe(e.Unit), csvSafe(e.Message),
	})
}
func (c *csvWriter) note(msg string) error {
	return c.c.Write([]string{"", "", "NOTE", "", "", csvSafe(msg)})
}
func (c *csvWriter) flush() error {
	c.c.Flush()
	if err := c.c.Error(); err != nil {
		return err
	}
	return c.w.Flush()
}

type jsonWriter struct {
	w   *bufio.Writer
	enc *json.Encoder
}

func (j *jsonWriter) write(e LogEntry) error {
	return j.enc.Encode(struct {
		Time string `json:"time"`
		LogEntry
		Level string `json:"level"`
	}{time.UnixMilli(e.T).Format(time.RFC3339Nano), e, priorityLabel(e.Priority)})
}
func (j *jsonWriter) note(msg string) error { return j.enc.Encode(map[string]string{"note": msg}) }
func (j *jsonWriter) flush() error          { return j.w.Flush() }

// logFormat renvoie extension et Content-Type d'un format d'export.
func logFormat(format string) (ext, ctype string, ok bool) {
	switch format {
	case "", "txt":
		return "log", "text/plain; charset=utf-8", true
	case "csv":
		return "csv", "text/csv; charset=utf-8", true
	case "json":
		return "ndjson", "application/x-ndjson", true
	}
	return "", "", false
}

func newLogWriter(format string, bw *bufio.Writer) logWriter {
	switch format {
	case "csv":
		cw := csv.NewWriter(bw)
		cw.Write([]string{"time", "priority", "level", "ident", "unit", "message"})
		return &csvWriter{w: bw, c: cw}
	case "json":
		return &jsonWriter{w: bw, enc: json.NewEncoder(bw)}
	default:
		return &txtWriter{bw}
	}
}

// handleLogExport : GET /api/logs/export?source=&priority=&grep=&range=|since=&until=&format=txt|csv|json
func (a *App) handleLogExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	source := q.Get("source")
	args, err := a.journalArgs(source, q.Get("priority"))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	from, to, err := parseExportRange(q.Get("range"), q.Get("since"), q.Get("until"), time.Now())
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	format := q.Get("format")
	ext, ctype, ok := logFormat(format)
	if !ok {
		httpError(w, http.StatusBadRequest, "format invalide (txt, csv, json)")
		return
	}
	grep := strings.ToLower(strings.TrimSpace(q.Get("grep")))
	if len(grep) > 200 {
		httpError(w, http.StatusBadRequest, "filtre trop long")
		return
	}

	select {
	case a.streamSlots <- struct{}{}:
		defer func() { <-a.streamSlots }()
	default:
		httpError(w, http.StatusTooManyRequests, "trop d'exports ou de flux en cours")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), exportTimeout)
	defer cancel()
	const jf = "2006-01-02 15:04:05"
	cmdArgs := append([]string{"--no-pager", "-o", "json", "--since", from.Format(jf), "--until", to.Format(jf)}, args...)
	cmd := exec.CommandContext(ctx, "journalctl", cmdArgs...)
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

	if source == "" {
		source = "all"
	}
	setDownloadHeaders(w, ctype, exportFilename("vps-logs", source, from.Format("20060102-1504"), to.Format("20060102-1504"))+"."+ext)
	bw := bufio.NewWriterSize(w, 64*1024)
	out := newLogWriter(format, bw)
	if format == "" || format == "txt" {
		header := fmt.Sprintf("vps-monitor %s — source=%s du %s au %s", version, source, from.Format(time.RFC3339), to.Format(time.RFC3339))
		if grep != "" {
			header += " — filtre=" + grep
		}
		out.note(header)
	}

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		e, ok := parseJournalLine(sc.Bytes())
		if !ok {
			continue
		}
		if grep != "" && !strings.Contains(strings.ToLower(e.Message), grep) && !strings.Contains(strings.ToLower(e.Ident), grep) {
			continue
		}
		if n >= exportMaxLines {
			out.note(fmt.Sprintf("export tronqué à %d lignes : réduire la période ou filtrer", exportMaxLines))
			cancel()
			break
		}
		if err := out.write(e); err != nil {
			cancel() // client parti
			return
		}
		n++
	}
	if n == 0 {
		out.note("aucune ligne sur cette période")
	}
	out.flush()
}

// handleHistoryCSV : GET /api/export/history.csv — historique 1 h des métriques.
func (a *App) handleHistoryCSV(w http.ResponseWriter, r *http.Request) {
	snap := a.sampler.snapshot(true)
	slugs := make([]string, 0, len(snap.Sites))
	for _, s := range snap.Sites {
		slugs = append(slugs, s.Slug)
	}
	sort.Strings(slugs)
	setDownloadHeaders(w, "text/csv; charset=utf-8", exportFilename("vps-metriques", snap.Host.Hostname, time.Now().Format("20060102-1504"))+".csv")
	cw := csv.NewWriter(w)
	head := []string{"time", "cpu_pct", "mem_pct", "steal_pct", "iowait_pct", "load1", "net_rx_Bps", "net_tx_Bps",
		"disk_read_Bps", "disk_write_Bps", "psi_cpu", "psi_mem", "psi_io"}
	for _, s := range slugs {
		head = append(head, s+"_conns", s+"_cpu_pct", s+"_mem_bytes")
	}
	cw.Write(head)
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', 2, 64) }
	for _, p := range snap.History {
		row := []string{time.Unix(p.T, 0).Format(time.RFC3339), f(p.CPU), f(p.Mem), f(p.Steal), f(p.IOWait), f(p.Load1),
			f(p.RxBps), f(p.TxBps), f(p.ReadBps), f(p.WriteBps), f(p.PSICPU), f(p.PSIMem), f(p.PSIIO)}
		for _, s := range slugs {
			if sp, ok := p.Sites[s]; ok {
				row = append(row, strconv.Itoa(sp.Conns), f(sp.CPU), strconv.FormatUint(sp.Mem, 10))
			} else {
				row = append(row, "", "", "")
			}
		}
		cw.Write(row)
	}
	cw.Flush()
}

// handleReportJSON : GET /api/export/report.json — instantané complet (rapport d'incident).
func (a *App) handleReportJSON(w http.ResponseWriter, r *http.Request) {
	snap := a.sampler.snapshot(true)
	setDownloadHeaders(w, "application/json", exportFilename("vps-rapport", snap.Host.Hostname, time.Now().Format("20060102-1504"))+".json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(struct {
		GeneratedAt string   `json:"generatedAt"`
		Version     string   `json:"version"`
		Snapshot    Snapshot `json:"snapshot"`
	}{time.Now().Format(time.RFC3339), version, snap})
}
