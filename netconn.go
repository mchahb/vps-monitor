package main

import (
	"bufio"
	"encoding/hex"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
)

var tcpStates = map[string]string{
	"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV", "04": "FIN_WAIT1",
	"05": "FIN_WAIT2", "06": "TIME_WAIT", "07": "CLOSE", "08": "CLOSE_WAIT",
	"09": "LAST_ACK", "0A": "LISTEN", "0B": "CLOSING",
}

type Socket struct {
	LocalIP    net.IP
	LocalPort  int
	RemoteIP   net.IP
	RemotePort int
	State      string
	UID        int
}

// parseHexAddr décode "0100007F:0BB8" (IPv4) ou l'équivalent IPv6 de /proc/net/tcp6.
// Le noyau écrit l'adresse en mots de 32 bits dans l'ordre de l'hôte (little-endian).
func parseHexAddr(s string) (net.IP, int, bool) {
	addr, portHex, ok := strings.Cut(s, ":")
	if !ok {
		return nil, 0, false
	}
	raw, err := hex.DecodeString(addr)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return nil, 0, false
	}
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = raw[i+3], raw[i+2], raw[i+1], raw[i]
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return nil, 0, false
	}
	return net.IP(raw), int(port), true
}

func readSocketsFile(path string) []Socket {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Socket
	sc := bufio.NewScanner(f)
	sc.Scan() // en-tête
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 8 {
			continue
		}
		lip, lport, ok1 := parseHexAddr(fs[1])
		rip, rport, ok2 := parseHexAddr(fs[2])
		if !ok1 || !ok2 {
			continue
		}
		uid, _ := strconv.Atoi(fs[7])
		out = append(out, Socket{
			LocalIP: lip, LocalPort: lport, RemoteIP: rip, RemotePort: rport,
			State: tcpStates[fs[3]], UID: uid,
		})
	}
	return out
}

func readSockets() []Socket {
	return append(readSocketsFile("/proc/net/tcp"), readSocketsFile("/proc/net/tcp6")...)
}

// readUsers lit /etc/passwd -> uid:nom.
func readUsers() map[int]string {
	users := map[int]string{}
	b, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return users
	}
	for _, l := range strings.Split(string(b), "\n") {
		fs := strings.Split(l, ":")
		if len(fs) < 3 {
			continue
		}
		if uid, err := strconv.Atoi(fs[2]); err == nil {
			users[uid] = fs[0]
		}
	}
	return users
}

type Listener struct {
	Addr string `json:"addr"`
	Port int    `json:"port"`
	User string `json:"user"`
}

type RemoteCount struct {
	IP    string `json:"ip"`
	Count int    `json:"count"`
}

type PortCount struct {
	Port  int    `json:"port"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

type ConnSummary struct {
	States      map[string]int `json:"states"`
	Established int            `json:"established"`
	Listeners   []Listener     `json:"listeners"`
	Inbound     []PortCount    `json:"inbound"`     // connexions établies par port local en écoute
	Outbound    []RemoteCount  `json:"outbound"`    // top des destinations sortantes
	SSHSessions []RemoteCount  `json:"sshSessions"` // pairs connectés au port SSH
}

func summarizeConnections(socks []Socket, users map[int]string, sshPort int, portLabels map[int]string) ConnSummary {
	s := ConnSummary{States: map[string]int{}}
	listening := map[int]bool{}
	seenListener := map[string]bool{}
	for _, k := range socks {
		if k.State != "LISTEN" {
			continue
		}
		listening[k.LocalPort] = true
		key := k.LocalIP.String() + ":" + strconv.Itoa(k.LocalPort)
		if seenListener[key] {
			continue
		}
		seenListener[key] = true
		s.Listeners = append(s.Listeners, Listener{Addr: k.LocalIP.String(), Port: k.LocalPort, User: users[k.UID]})
	}
	inbound := map[int]int{}
	outbound := map[string]int{}
	ssh := map[string]int{}
	for _, k := range socks {
		s.States[k.State]++
		if k.State != "ESTABLISHED" {
			continue
		}
		s.Established++
		switch {
		case listening[k.LocalPort]:
			inbound[k.LocalPort]++
			if k.LocalPort == sshPort {
				ssh[k.RemoteIP.String()]++
			}
		case !k.RemoteIP.IsLoopback():
			outbound[k.RemoteIP.String()]++
		}
	}
	for p, n := range inbound {
		s.Inbound = append(s.Inbound, PortCount{Port: p, Label: portLabels[p], Count: n})
	}
	sort.Slice(s.Inbound, func(i, j int) bool { return s.Inbound[i].Count > s.Inbound[j].Count })
	s.Outbound = topCounts(outbound, 10)
	s.SSHSessions = topCounts(ssh, 50)
	sort.Slice(s.Listeners, func(i, j int) bool { return s.Listeners[i].Port < s.Listeners[j].Port })
	return s
}

func topCounts(m map[string]int, n int) []RemoteCount {
	out := make([]RemoteCount, 0, len(m))
	for ip, c := range m {
		out = append(out, RemoteCount{IP: ip, Count: c})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].IP < out[j].IP
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}
