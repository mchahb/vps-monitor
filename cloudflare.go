package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Il n'y a pas de reverse proxy local (le trafic arrive par le tunnel directement sur
// les conteneurs) : la source de vérité des visiteurs est l'API Analytics de Cloudflare.

const cfGraphQL = "https://api.cloudflare.com/client/v4/graphql"
const cfCacheTTL = 5 * time.Minute

type HourPoint struct {
	T        int64 `json:"t"`
	Requests int   `json:"requests"`
	Visits   int   `json:"visits"`
}

type NamedCount struct {
	Name     string `json:"name"`
	Requests int    `json:"requests"`
}

type HostStats struct {
	Host       string                  `json:"host"`
	Requests   int                     `json:"requests"`
	Visits     int                     `json:"visits"`
	Bytes      int64                   `json:"bytes"`
	Err4xxPct  float64                 `json:"err4xxPct"`
	Err5xxPct  float64                 `json:"err5xxPct"`
	CachedPct  float64                 `json:"cachedPct"`
	PeakHour   int64                   `json:"peakHour"` // début de l'heure la plus chargée (visites)
	Hourly     []HourPoint             `json:"hourly"`
	Breakdowns map[string][]NamedCount `json:"breakdowns"`
}

type DayPoint struct {
	Date      string `json:"date"`
	Uniques   int    `json:"uniques"`
	Requests  int    `json:"requests"`
	PageViews int    `json:"pageViews"`
	Threats   int    `json:"threats"`
	Bytes     int64  `json:"bytes"`
	Cached    int    `json:"cached"`
}

type VisitorStats struct {
	Configured bool              `json:"configured"`
	Demo       bool              `json:"demo"`
	Error      string            `json:"error,omitempty"`
	DailyError string            `json:"dailyError,omitempty"`
	PanelErrs  map[string]string `json:"panelErrors,omitempty"`
	Since      int64             `json:"since"`
	UpdatedAt  int64             `json:"updatedAt"`
	Hosts      []HostStats       `json:"hosts"`
	Daily      []DayPoint        `json:"daily"`
}

// Panneaux de répartition : une requête GraphQL chacun, pour qu'un champ refusé
// (plan, droits) n'empêche pas l'affichage des autres.
var cfBreakdowns = []struct{ key, dim string }{
	{"countries", "clientCountryName"},
	{"paths", "clientRequestPath"},
	{"statuses", "edgeResponseStatus"},
	{"referers", "clientRefererHost"},
	{"devices", "clientDeviceType"},
	{"browsers", "userAgentBrowser"},
	{"cache", "cacheStatus"},
}

type Cloudflare struct {
	token, zone string
	demo        bool
	demoHosts   func() []string
	client      *http.Client

	mu      sync.Mutex
	cached  *VisitorStats
	fetched time.Time
}

func newCloudflare(cfg *Config, hosts func() []string) *Cloudflare {
	return &Cloudflare{
		token: cfg.CFAPIToken, zone: cfg.CFZoneID, demo: cfg.CFDemo, demoHosts: hosts,
		client: &http.Client{Timeout: 20 * time.Second},
	}
}

func (c *Cloudflare) query(ctx context.Context, q string, vars map[string]any, out any) error {
	body, _ := json.Marshal(map[string]any{"query": q, "variables": vars})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, cfGraphQL, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return fmt.Errorf("réponse Cloudflare illisible (HTTP %d)", resp.StatusCode)
	}
	if len(env.Errors) > 0 {
		msgs := make([]string, len(env.Errors))
		for i, e := range env.Errors {
			msgs[i] = e.Message
		}
		return fmt.Errorf("%s", strings.Join(msgs, " · "))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.Unmarshal(env.Data, out)
}

const adaptiveFilter = `filter: {datetime_geq: $since, datetime_lt: $until, requestSource: "eyeball"}`

const hourlyQuery = `query($zone: String!, $since: Time!, $until: Time!) {
  viewer { zones(filter: {zoneTag: $zone}) {
    rows: httpRequestsAdaptiveGroups(limit: 5000, ` + adaptiveFilter + `, orderBy: [datetimeHour_ASC]) {
      count sum { visits edgeResponseBytes } dimensions { datetimeHour clientRequestHTTPHost }
    }
  } }
}`

const breakdownQuery = `query($zone: String!, $since: Time!, $until: Time!) {
  viewer { zones(filter: {zoneTag: $zone}) {
    rows: httpRequestsAdaptiveGroups(limit: 1000, ` + adaptiveFilter + `, orderBy: [count_DESC]) {
      count dimensions { %s clientRequestHTTPHost }
    }
  } }
}`

const dailyQuery = `query($zone: String!, $since: Date!) {
  viewer { zones(filter: {zoneTag: $zone}) {
    days: httpRequests1dGroups(limit: 31, filter: {date_geq: $since}, orderBy: [date_ASC]) {
      dimensions { date } sum { requests pageViews threats bytes cachedRequests } uniq { uniques }
    }
  } }
}`

type zoneRows struct {
	Viewer struct {
		Zones []struct {
			Rows []struct {
				Count int `json:"count"`
				Sum   struct {
					Visits int   `json:"visits"`
					Bytes  int64 `json:"edgeResponseBytes"`
				} `json:"sum"`
				Dim map[string]any `json:"dimensions"`
			} `json:"rows"`
		} `json:"zones"`
	} `json:"viewer"`
}

func (c *Cloudflare) Stats(ctx context.Context) *VisitorStats {
	if !c.demo && (c.token == "" || c.zone == "") {
		return &VisitorStats{Configured: false}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil && time.Since(c.fetched) < cfCacheTTL {
		return c.cached
	}
	var st *VisitorStats
	if c.demo {
		st = demoStats(c.demoHosts(), time.Now())
	} else {
		st = c.fetch(ctx)
	}
	// En cas d'échec on garde les dernières données valides, avec l'erreur affichée.
	if st.Error != "" && c.cached != nil && c.cached.Error == "" {
		prev := *c.cached
		prev.Error = st.Error
		return &prev
	}
	c.cached, c.fetched = st, time.Now()
	return st
}

// cachedStats renvoie les dernières données sans déclencher d'appel réseau.
func (c *Cloudflare) cachedStats() *VisitorStats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cached
}

// alerts : taux d'erreurs 5xx vus par les visiteurs (depuis le cache, sans appel API).
func (c *Cloudflare) alerts() []Alert {
	st := c.cachedStats()
	if st == nil || st.Demo {
		return nil
	}
	var out []Alert
	for _, h := range st.Hosts {
		if h.Requests >= 50 && h.Err5xxPct >= 5 {
			out = append(out, Alert{
				Key: "cf-5xx:" + h.Host, Level: "warning", Target: "tab:visitors",
				Title:  fmt.Sprintf("%s : %.1f %% d'erreurs 5xx (24 h)", h.Host, h.Err5xxPct),
				Detail: "Mesuré à l'edge Cloudflare : erreurs serveur vues par les visiteurs (502 = conteneur injoignable).",
			})
		}
	}
	return out
}

func dimString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return fmt.Sprintf("%.0f", x)
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}

func (c *Cloudflare) fetch(ctx context.Context) *VisitorStats {
	until := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	since := until.Add(-24 * time.Hour)
	st := &VisitorStats{Configured: true, Since: since.Unix(), UpdatedAt: time.Now().Unix(), PanelErrs: map[string]string{}}
	vars := map[string]any{"zone": c.zone, "since": since.Format(time.RFC3339), "until": until.Format(time.RFC3339)}

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		hourly zoneRows
		hErr   error
		panels = map[string][]rowDim{}
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		hErr = c.query(ctx, hourlyQuery, vars, &hourly)
	}()
	for _, b := range cfBreakdowns {
		wg.Add(1)
		go func(key, dim string) {
			defer wg.Done()
			var zr zoneRows
			err := c.query(ctx, fmt.Sprintf(breakdownQuery, dim), vars, &zr)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				st.PanelErrs[key] = err.Error()
				return
			}
			if len(zr.Viewer.Zones) > 0 {
				for _, r := range zr.Viewer.Zones[0].Rows {
					panels[key] = append(panels[key], rowDim{host: dimString(r.Dim["clientRequestHTTPHost"]), name: dimString(r.Dim[dim]), count: r.Count})
				}
			}
		}(b.key, b.dim)
	}
	var daily struct {
		Viewer struct {
			Zones []struct {
				Days []struct {
					Dim struct {
						Date string `json:"date"`
					} `json:"dimensions"`
					Sum struct {
						Requests  int   `json:"requests"`
						PageViews int   `json:"pageViews"`
						Threats   int   `json:"threats"`
						Bytes     int64 `json:"bytes"`
						Cached    int   `json:"cachedRequests"`
					} `json:"sum"`
					Uniq struct {
						Uniques int `json:"uniques"`
					} `json:"uniq"`
				} `json:"days"`
			} `json:"zones"`
		} `json:"viewer"`
	}
	var dErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		dErr = c.query(ctx, dailyQuery, map[string]any{"zone": c.zone, "since": time.Now().UTC().AddDate(0, 0, -29).Format("2006-01-02")}, &daily)
	}()
	wg.Wait()

	switch {
	case hErr != nil:
		st.Error = hErr.Error()
	case len(hourly.Viewer.Zones) == 0:
		st.Error = "zone introuvable (vérifie CF_ZONE_ID et les droits du token)"
	default:
		var rows []hourRow
		for _, r := range hourly.Viewer.Zones[0].Rows {
			rows = append(rows, hourRow{host: dimString(r.Dim["clientRequestHTTPHost"]), hour: dimString(r.Dim["datetimeHour"]),
				count: r.Count, visits: r.Sum.Visits, bytes: r.Sum.Bytes})
		}
		st.Hosts = buildHostStats(rows, panels, since)
	}
	if dErr != nil {
		st.DailyError = dErr.Error()
	} else if len(daily.Viewer.Zones) > 0 {
		for _, d := range daily.Viewer.Zones[0].Days {
			st.Daily = append(st.Daily, DayPoint{
				Date: d.Dim.Date, Uniques: d.Uniq.Uniques, Requests: d.Sum.Requests, PageViews: d.Sum.PageViews,
				Threats: d.Sum.Threats, Bytes: d.Sum.Bytes, Cached: d.Sum.Cached,
			})
		}
	}
	if len(st.PanelErrs) == 0 {
		st.PanelErrs = nil
	}
	return st
}

type hourRow struct {
	host, hour    string
	count, visits int
	bytes         int64
}

type rowDim struct {
	host, name string
	count      int
}

func buildHostStats(hourly []hourRow, panels map[string][]rowDim, since time.Time) []HostStats {
	byHost := map[string]*HostStats{}
	get := func(h string) *HostStats {
		if hs, ok := byHost[h]; ok {
			return hs
		}
		hs := &HostStats{Host: h, Hourly: make([]HourPoint, 24), Breakdowns: map[string][]NamedCount{}}
		for i := range hs.Hourly {
			hs.Hourly[i].T = since.Add(time.Duration(i) * time.Hour).Unix()
		}
		byHost[h] = hs
		return hs
	}
	for _, r := range hourly {
		hs := get(r.host)
		hs.Requests += r.count
		hs.Visits += r.visits
		hs.Bytes += r.bytes
		if t, err := time.Parse(time.RFC3339, r.hour); err == nil {
			if i := int(t.Sub(since) / time.Hour); i >= 0 && i < 24 {
				hs.Hourly[i].Requests += r.count
				hs.Hourly[i].Visits += r.visits
			}
		}
	}
	for key, rows := range panels {
		for _, r := range rows {
			name := r.name
			switch {
			case key == "countries" && (name == "" || name == "XX" || name == "T1"):
				name = "Inconnu"
			case key == "referers" && name == "":
				name = "(accès direct)"
			case name == "":
				name = "(inconnu)"
			}
			hs := get(r.host)
			hs.Breakdowns[key] = append(hs.Breakdowns[key], NamedCount{Name: name, Requests: r.count})
		}
	}
	out := make([]HostStats, 0, len(byHost))
	for _, hs := range byHost {
		var total, e4, e5, cached int
		for _, s := range hs.Breakdowns["statuses"] {
			total += s.Requests
			switch {
			case strings.HasPrefix(s.Name, "4"):
				e4 += s.Requests
			case strings.HasPrefix(s.Name, "5"):
				e5 += s.Requests
			}
		}
		if total > 0 {
			hs.Err4xxPct, hs.Err5xxPct = 100*float64(e4)/float64(total), 100*float64(e5)/float64(total)
		}
		total = 0
		for _, s := range hs.Breakdowns["cache"] {
			total += s.Requests
			if s.Name == "hit" || s.Name == "stale" || s.Name == "revalidated" || s.Name == "updating" {
				cached += s.Requests
			}
		}
		if total > 0 {
			hs.CachedPct = 100 * float64(cached) / float64(total)
		}
		best := -1
		for _, h := range hs.Hourly {
			if h.Visits > best {
				best, hs.PeakHour = h.Visits, h.T
			}
		}
		for key, l := range hs.Breakdowns {
			sort.SliceStable(l, func(i, j int) bool { return l[i].Requests > l[j].Requests })
			if len(l) > 10 {
				l = l[:10]
			}
			hs.Breakdowns[key] = l
		}
		out = append(out, *hs)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Requests > out[j].Requests })
	return out
}

// demoStats fabrique des données plausibles (courbe jour/nuit) pour tester l'interface
// sans token Cloudflare. Clairement signalé « démo » dans l'UI.
func demoStats(hosts []string, now time.Time) *VisitorStats {
	until := now.UTC().Truncate(time.Hour).Add(time.Hour)
	since := until.Add(-24 * time.Hour)
	st := &VisitorStats{Configured: true, Demo: true, Since: since.Unix(), UpdatedAt: now.Unix()}
	if len(hosts) == 0 {
		hosts = []string{"exemple.com"}
	}
	var rows []hourRow
	panels := map[string][]rowDim{}
	pick := map[string][]string{
		"countries": {"France", "United States", "Germany", "Belgium", "Canada", "Morocco", "Switzerland", "Inconnu"},
		"paths":     {"/", "/api/health", "/projets", "/contact", "/_next/static/chunks/main.js", "/favicon.ico", "/robots.txt", "/wp-login.php"},
		"statuses":  {"200", "304", "404", "301", "503", "403"},
		"referers":  {"", "www.google.com", "www.linkedin.com", "github.com", "t.co", "duckduckgo.com"},
		"devices":   {"desktop", "mobile", "tablet"},
		"browsers":  {"Chrome", "Safari", "Firefox", "Edge", "ChromeMobile", "MobileSafari"},
		"cache":     {"dynamic", "hit", "miss", "none"},
	}
	for hi, host := range hosts {
		h := fnv.New64a()
		h.Write([]byte(host))
		rng := rand.New(rand.NewPCG(h.Sum64(), uint64(until.Unix()/3600)))
		scale := 60.0 / float64(hi+1)
		total := 0
		for i := 0; i < 24; i++ {
			t := since.Add(time.Duration(i) * time.Hour)
			local := float64(t.In(time.Local).Hour())
			curve := 0.15 + 0.85*math.Max(0, math.Sin((local-6)/16*math.Pi)) // creux la nuit, pic l'après-midi
			visits := int(scale * curve * (0.7 + 0.6*rng.Float64()))
			reqs := visits*int(6+rng.IntN(6)) + rng.IntN(20)
			total += reqs
			rows = append(rows, hourRow{host: host, hour: t.Format(time.RFC3339), count: reqs, visits: visits, bytes: int64(reqs) * int64(18000+rng.IntN(30000))})
		}
		for key, names := range pick {
			remaining := total
			for i, n := range names {
				share := remaining / 2
				if i == len(names)-1 {
					share = remaining
				}
				if key == "statuses" && n == "503" {
					share = total / 200
				}
				remaining -= share
				panels[key] = append(panels[key], rowDim{host: host, name: n, count: share})
			}
		}
	}
	st.Hosts = buildHostStats(rows, panels, since)
	day := now.UTC().AddDate(0, 0, -29)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 30; i++ {
		d := day.AddDate(0, 0, i)
		weekend := d.Weekday() == time.Saturday || d.Weekday() == time.Sunday
		u := 180 + i*6 + rng.IntN(90)
		if weekend {
			u = u * 6 / 10
		}
		st.Daily = append(st.Daily, DayPoint{
			Date: d.Format("2006-01-02"), Uniques: u, Requests: u * 14, PageViews: u * 3,
			Threats: rng.IntN(25), Bytes: int64(u) * 900_000, Cached: u * 4,
		})
	}
	return st
}
