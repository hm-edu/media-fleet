package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// The part of "tailscale status --json" that is used here.
type tsStatus struct {
	BackendState string
	Peer         map[string]tsPeer
}

type tsPeer struct {
	DNSName      string
	TailscaleIPs []string
	Online       bool
}

func (p tsPeer) name() string { return strings.SplitN(p.DNSName, ".", 2)[0] }

func (p tsPeer) ip() string {
	if len(p.TailscaleIPs) == 0 {
		return ""
	}
	return p.TailscaleIPs[0]
}

type router struct {
	name   string
	ip     string // tailnet address
	online bool
}

func (a *app) tailnet() (*tsStatus, error) {
	out, err := run(nil, a.tsBin, "status", "--json")
	var st tsStatus
	if jerr := json.Unmarshal([]byte(out), &st); jerr != nil {
		if err != nil {
			return nil, fmt.Errorf("cannot ask the tailscale client (%s): %v", a.tsBin, err)
		}
		return nil, fmt.Errorf("unexpected answer from the tailscale client: %v", jerr)
	}
	return &st, nil
}

// peers lists the fleet: every tailnet machine whose name starts with the
// prefix, in natural order (router-2 before router-10).
func (a *app) peers() ([]router, error) {
	st, err := a.tailnet()
	if err != nil {
		return nil, err
	}
	var list []router
	for _, p := range st.Peer {
		if strings.HasPrefix(p.name(), a.cfg.Prefix) {
			list = append(list, router{p.name(), p.ip(), p.Online})
		}
	}
	sort.Slice(list, func(i, j int) bool { return naturalLess(list[i].name, list[j].name) })
	return list, nil
}

// jumpIP is the tailnet address of the jump host, or "" if it is not there.
func (a *app) jumpIP() string {
	a.jumpOnce.Do(func() {
		st, err := a.tailnet()
		if err != nil {
			return
		}
		for _, p := range st.Peer {
			if p.name() == a.cfg.Jump.Host {
				a.jumpAddr = p.ip()
				return
			}
		}
	})
	return a.jumpAddr
}

// targets expands "all", names and bare numbers into online routers.
func (a *app) targets(args []string) ([]router, error) {
	if len(args) == 0 {
		return nil, errors.New("which routers? give names, numbers or 'all'")
	}
	all, err := a.peers()
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("no %s* machine visible - is Tailscale running and logged in to the right tailnet? (fleet doctor)", a.cfg.Prefix)
	}
	var list []router
	if args[0] == "all" {
		for _, r := range all {
			if r.online {
				list = append(list, r)
			}
		}
		if len(list) == 0 {
			return nil, fmt.Errorf("none of the %d routers is online on the tailnet", len(all))
		}
		return list, nil
	}
	for _, want := range args {
		name := a.routerName(want)
		found := false
		for _, r := range all {
			if r.name != name {
				continue
			}
			if !r.online {
				return nil, fmt.Errorf("%s is not online on the tailnet (try: fleet jump %s)", name, name)
			}
			list, found = append(list, r), true
		}
		if !found {
			return nil, fmt.Errorf("unknown router: %s", want)
		}
	}
	return list, nil
}

// naturalLess orders strings so that runs of digits compare as numbers.
func naturalLess(a, b string) bool {
	for a != "" && b != "" {
		da, db := digitPrefix(a), digitPrefix(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
}

func digitPrefix(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

// ------------------------------------------------- routers.tsv ----

// known is what was last seen of a router: enough to find it on the
// fallback path when it is not on the tailnet.
type known struct{ name, ip, mac, date string }

func (a *app) readKnown() []known {
	data, _ := os.ReadFile(a.path(routersFile))
	var list []known
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Split(strings.TrimRight(line, "\r"), "\t"); len(f) >= 3 && f[0] != "" {
			k := known{name: f[0], ip: f[1], mac: f[2]}
			if len(f) > 3 {
				k.date = f[3]
			}
			list = append(list, k)
		}
	}
	return list
}

func (a *app) lookup(name string) (known, bool) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	for _, k := range a.readKnown() {
		if k.name == name {
			return k, true
		}
	}
	return known{}, false
}

// remember keeps a router's uplink address and MAC for the fallback path.
func (a *app) remember(name string, s status) {
	ip, mac := s["uplink_ip"], s["sta_mac"]
	if ip == "" || mac == "" {
		return
	}
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	list := []known{{name, ip, mac, time.Now().Format("2006-01-02")}}
	for _, k := range a.readKnown() {
		if k.name != name {
			list = append(list, k)
		}
	}
	sort.Slice(list, func(i, j int) bool { return naturalLess(list[i].name, list[j].name) })
	var b strings.Builder
	for _, k := range list {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", k.name, k.ip, k.mac, k.date)
	}
	tmp := a.path(routersFile + ".new")
	if os.WriteFile(tmp, []byte(b.String()), 0o644) == nil {
		os.Rename(tmp, a.path(routersFile))
	}
}
