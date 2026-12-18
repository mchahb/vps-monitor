package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

type UnitStatus struct {
	Name     string `json:"name"`
	Active   string `json:"active"`
	Sub      string `json:"sub"`
	Since    string `json:"since"`
	Restarts int    `json:"restarts"`
	Found    bool   `json:"found"`
}

// unitStatuses interroge systemd (lecture seule, sans privilège).
func unitStatuses(ctx context.Context, units []string) []UnitStatus {
	if len(units) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append([]string{"show", "--no-pager", "--property=Id,ActiveState,SubState,ActiveEnterTimestamp,NRestarts,LoadState"}, units...)
	out, _ := exec.CommandContext(ctx, "systemctl", args...).Output()
	blocks := strings.Split(strings.TrimSpace(string(out)), "\n\n")
	res := make([]UnitStatus, 0, len(units))
	for i, u := range units {
		st := UnitStatus{Name: u, Active: "inconnu"}
		if i < len(blocks) {
			props := map[string]string{}
			for _, l := range strings.Split(blocks[i], "\n") {
				if k, v, ok := strings.Cut(l, "="); ok {
					props[k] = v
				}
			}
			st.Found = props["LoadState"] == "loaded"
			st.Active, st.Sub, st.Since = props["ActiveState"], props["SubState"], props["ActiveEnterTimestamp"]
			st.Restarts, _ = strconv.Atoi(props["NRestarts"])
			if !st.Found {
				st.Active = "absent"
			}
		}
		res = append(res, st)
	}
	return res
}

type TailscalePeer struct {
	Name     string   `json:"name"`
	DNSName  string   `json:"dnsName"`
	IPs      []string `json:"ips"`
	OS       string   `json:"os"`
	Online   bool     `json:"online"`
	LastSeen string   `json:"lastSeen"`
	User     string   `json:"user"`
	Tags     []string `json:"tags"`
	Self     bool     `json:"self"`
}

type TailscaleInfo struct {
	Available bool            `json:"available"`
	Error     string          `json:"error,omitempty"`
	State     string          `json:"state"`
	Peers     []TailscalePeer `json:"peers"`
}

type tsNode struct {
	HostName     string
	DNSName      string
	TailscaleIPs []string
	OS           string
	Online       bool
	LastSeen     string
	UserID       int64
	Tags         []string
}

func tailscaleStatus(ctx context.Context) TailscaleInfo {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "tailscale", "status", "--json").Output()
	if err != nil {
		return TailscaleInfo{Error: "tailscale status: " + err.Error()}
	}
	var raw struct {
		BackendState string
		Self         tsNode
		Peer         map[string]tsNode
		User         map[string]struct{ LoginName string }
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return TailscaleInfo{Error: "réponse tailscale illisible"}
	}
	conv := func(n tsNode, self bool) TailscalePeer {
		return TailscalePeer{
			Name: n.HostName, DNSName: strings.TrimSuffix(n.DNSName, "."), IPs: n.TailscaleIPs, OS: n.OS,
			Online: n.Online || self, LastSeen: n.LastSeen, Tags: n.Tags, Self: self,
			User: raw.User[strconv.FormatInt(n.UserID, 10)].LoginName,
		}
	}
	info := TailscaleInfo{Available: true, State: raw.BackendState, Peers: []TailscalePeer{conv(raw.Self, true)}}
	for _, p := range raw.Peer {
		info.Peers = append(info.Peers, conv(p, false))
	}
	sort.SliceStable(info.Peers, func(i, j int) bool {
		a, b := info.Peers[i], info.Peers[j]
		if a.Self != b.Self {
			return a.Self
		}
		if a.Online != b.Online {
			return a.Online
		}
		return a.Name < b.Name
	})
	return info
}

type LoginSession struct {
	User  string `json:"user"`
	TTY   string `json:"tty"`
	Since string `json:"since"`
	From  string `json:"from"`
}

// loggedInUsers lit utmp via `who` (sessions interactives ouvertes).
func loggedInUsers(ctx context.Context) []LoginSession {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "who").Output()
	if err != nil {
		return nil
	}
	var res []LoginSession
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fs := strings.Fields(l)
		if len(fs) < 4 {
			continue
		}
		s := LoginSession{User: fs[0], TTY: fs[1], Since: fs[2] + " " + fs[3]}
		if last := fs[len(fs)-1]; strings.HasPrefix(last, "(") {
			s.From = strings.Trim(last, "()")
		}
		res = append(res, s)
	}
	return res
}
