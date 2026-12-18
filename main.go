package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

// version est injectée au build par la CI (-X main.version=<sha>).
var version = "dev"

type App struct {
	cfg         *Config
	sampler     *Sampler
	cf          *Cloudflare
	streamSlots chan struct{}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// auth n'accepte que les requêtes relayées par `tailscale serve`, qui pose
// Tailscale-User-Login après avoir authentifié le pair WireGuard. Le service
// n'écoute que sur loopback, donc l'en-tête ne peut pas venir d'Internet.
func (a *App) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.RequireTSHeader {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
				httpError(w, http.StatusForbidden, "accès uniquement via tailscale serve")
				return
			}
			login := r.Header.Get("Tailscale-User-Login")
			if login == "" {
				httpError(w, http.StatusForbidden, "identité Tailscale absente (nœud taggé ou accès hors tailscale serve)")
				return
			}
			if len(a.cfg.AllowedUsers) > 0 && !contains(a.cfg.AllowedUsers, login) {
				log.Printf("accès refusé pour %s", login)
				httpError(w, http.StatusForbidden, "utilisateur Tailscale non autorisé")
				return
			}
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServerFS(static))

	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{
			"login": r.Header.Get("Tailscale-User-Login"),
			"name":  r.Header.Get("Tailscale-User-Name"),
		})
	})
	mux.HandleFunc("GET /api/overview", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.sampler.snapshot(r.URL.Query().Get("history") == "1"))
	})
	mux.HandleFunc("GET /api/services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.sampler.snapshot(false).Units)
	})
	mux.HandleFunc("GET /api/connections", func(w http.ResponseWriter, r *http.Request) {
		summary := summarizeConnections(readSockets(), readUsers(), a.cfg.SSHPort, a.sampler.portLabels())
		writeJSON(w, map[string]any{
			"summary":   summary,
			"tailscale": tailscaleStatus(r.Context()),
			"logins":    loggedInUsers(r.Context()),
		})
	})
	mux.HandleFunc("GET /api/visitors", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, a.cf.Stats(r.Context()))
	})
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]string{"version": version})
	})
	mux.HandleFunc("GET /api/log-sources", func(w http.ResponseWriter, r *http.Request) {
		type src struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Group string `json:"group"`
		}
		var out []src
		for _, s := range a.sampler.snapshot(false).Sites {
			if s.UID >= 0 {
				group := map[string]string{"site": "Sites", "worker": "Workers"}[s.Kind]
				out = append(out, src{"site:" + s.Slug, s.Slug + " — " + s.Unit, group})
				out = append(out, src{"siteuser:" + s.Slug, s.Slug + " — tout " + s.User, group})
			}
		}
		for _, u := range a.cfg.SystemUnits {
			out = append(out, src{"unit:" + u, u, "Services"})
		}
		out = append(out, src{"kernel", "noyau", "Système"}, src{"all", "tout le journal", "Système"})
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /api/logs", a.handleLogs)
	mux.HandleFunc("GET /api/logs/stream", a.handleLogStream)
	mux.HandleFunc("GET /api/logs/export", a.handleLogExport)
	mux.HandleFunc("GET /api/export/history.csv", a.handleHistoryCSV)
	mux.HandleFunc("GET /api/export/report.json", a.handleReportJSON)

	// /healthz hors authentification : sert au health-gate du déploiement.
	// Ne renvoie aucune donnée (juste « ok » et la version).
	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte("ok " + version + "\n"))
	})
	root.Handle("/", a.auth(mux))
	return root
}

func main() {
	log.SetFlags(0)
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if !cfg.RequireTSHeader && !strings.HasPrefix(cfg.ListenAddr, "127.") && !strings.HasPrefix(cfg.ListenAddr, "localhost") {
		log.Printf("ATTENTION: REQUIRE_TAILSCALE_HEADER=false sur %s — aucune authentification", cfg.ListenAddr)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sampler := newSampler(cfg)
	cf := newCloudflare(cfg, sampler.domains)
	sampler.extraAlerts = cf.alerts
	app := &App{cfg: cfg, sampler: sampler, cf: cf, streamSlots: make(chan struct{}, 6)}
	go app.sampler.run(ctx)
	if cfg.CFDemo {
		log.Printf("CF_DEMO=true : l'onglet Visiteurs affiche des données FICTIVES")
	}

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           app.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	log.Printf("vps-monitor %s écoute sur %s", version, cfg.ListenAddr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
