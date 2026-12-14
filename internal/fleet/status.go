package fleet

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
)

// Styled text is only ever written with printf, which drops the colours
// when the output is not a terminal or NO_COLOR is set.
var (
	good = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	warn = lipgloss.NewStyle().Foreground(lipgloss.Color("3"))
	fail = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	head = lipgloss.NewStyle().Bold(true)
)

func printf(format string, a ...any) { lipgloss.Fprintf(os.Stdout, format, a...) }

func say(format string, a ...any) { printf(format+"\n", a...) }

func step(label string) { printf("  %-34s", label) }

func ok(detail string) {
	if detail != "" {
		detail = "  (" + detail + ")"
	}
	say("%s%s", good.Render("ok"), detail)
}

// bad prints the failed half of a step line and returns the error to pass up.
func bad(detail string) error {
	if detail != "" {
		detail = "  (" + detail + ")"
	}
	say("%s%s", fail.Render("FAILED"), detail)
	return errReported
}

// cell pads first and colours afterwards, so columns stay aligned.
func cell(width int, text string, style lipgloss.Style) string {
	return style.Render(fmt.Sprintf("%-*s", width, text))
}

var plain = lipgloss.NewStyle()

func (a *app) nameWidth(list []router) int {
	w := 18
	for _, r := range list {
		if len(r.name)+2 > w {
			w = len(r.name) + 2
		}
	}
	return w
}

func (a *app) cmdList() error {
	list, err := a.peers()
	if err != nil {
		return err
	}
	w := a.nameWidth(list)
	say("%s", head.Render(fmt.Sprintf("%-*s %-16s %-8s %-15s %s", w, "NAME", "TAILSCALE-IP", "ONLINE", "LAST-UPLINK-IP", "STA-MAC")))
	for _, r := range list {
		k, _ := a.lookup(r.name)
		online := cell(8, "yes", good)
		if !r.online {
			online = cell(8, "no", warn)
		}
		say("%-*s %-16s %s %-15s %s", w, r.name, r.ip, online, k.ip, k.mac)
	}
	return nil
}

// each runs f for every router at the same time and waits for all.
func each(list []router, f func(i int, r router)) {
	var wg sync.WaitGroup
	for i, r := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(i, r)
		}()
	}
	wg.Wait()
}

// probe is a router's status plus whether the fallback path works.
type probe struct {
	st       status
	err      error
	fallback bool
}

func (a *app) probeAll(list []router) []probe {
	probes := make([]probe, len(list))
	each(list, func(i int, r router) {
		p := &probes[i]
		p.st, p.err = a.fetchStatus(r.ip)
		p.fallback = a.jumpOK(p.st["uplink_ip"])
	})
	return probes
}

func yesNo(b bool, yes, no string) string {
	if b {
		return yes
	}
	return no
}

func (a *app) cmdStatus(args []string) error {
	if len(args) == 0 {
		args = []string{"all"}
	}
	list, err := a.targets(args)
	if err != nil {
		return err
	}
	probes := a.probeAll(list)
	country := a.cfg.Router.WifiCountry
	w := a.nameWidth(list)
	say("%s", head.Render(fmt.Sprintf("%-*s %-8s %-9s %-8s %-10s %-7s %-7s %-9s %-15s %s", w,
		"NAME", "RELEASE", "TAILSCALE", "STATE", "NTP-OFFSET", "RELAYD", "KIT", "FALLBACK", "UPLINK", "NOTES")))
	for i, r := range list {
		st := probes[i].st
		if probes[i].err != nil && len(st) == 0 {
			say("%-*s %s", w, r.name, fail.Render("unreachable over Tailscale SSH"))
			continue
		}
		var notes []string
		note := func(cond bool, text string) {
			if cond {
				notes = append(notes, text)
			}
		}
		note(st["root_password"] == "EMPTY", "EMPTY-ROOT-PASSWORD")
		note(st["ts_init_nologs"] != "0" && st["ts_init_nologs"] != "", "ts-nologs")
		note(st["ts_health"] != "", "ts-health-warnings")
		note(st["sta_mac_pinned"] == "" && st["kit_version"] != "none", "mac-not-pinned")
		note(strings.Contains(st["pkg_last"], "NOT-HEALTHY"), "package-upgrade-failed")
		// Wi-Fi country and IPv6 layout from the site's settings, applied by the kit
		switch st["netconf"] {
		case "pending":
			note(true, "network-settings-pending")
		case "failed":
			note(true, "NETWORK-SETTINGS-ROLLED-BACK")
		case "ok":
			note(country != "" && st["wifi_country"] != country, "wifi-country="+st["wifi_country"])
		}
		offset := st["ntp_offset"]
		if len(offset) > 9 {
			offset = offset[:9]
		}
		patched := st["relayd_patched"] == "yes"
		hasKit := st["kit_version"] != "none"
		printf("%-*s %-8s %-9s %s %-10s %s %s %s %-15s %s\n", w, r.name, st["release"], st["ts_version"],
			cell(8, st["ts_state"], map[bool]lipgloss.Style{true: plain, false: warn}[st["ts_state"] == "Running"]),
			offset,
			cell(7, yesNo(patched, "patched", "stock"), map[bool]lipgloss.Style{true: plain, false: fail}[patched]),
			cell(7, yesNo(hasKit, "ok", "none"), map[bool]lipgloss.Style{true: plain, false: fail}[hasKit]),
			cell(9, yesNo(probes[i].fallback, "ok", "NO"), map[bool]lipgloss.Style{true: good, false: fail}[probes[i].fallback]),
			st["uplink_ip"], warn.Render(strings.Join(notes, " ")))
		a.remember(r.name, st)
	}
	return nil
}

// hardenOne installs the kit on a router; quiet unless it fails.
func (a *app) hardenOne(r router, k kit) error {
	out, err := captureAll(a.ts(r.ip), kitInstallCommand(""), bytes.NewReader(k.tar()))
	if err != nil {
		return fmt.Errorf("kit install failed: %v %s", err, strings.TrimSpace(out))
	}
	return nil
}

func (a *app) cmdHarden(args []string) error {
	list, err := a.targets(args)
	if err != nil {
		return err
	}
	k, err := a.stageKit()
	if err != nil {
		return err
	}
	probes := make([]probe, len(list))
	each(list, func(i int, r router) {
		p := &probes[i]
		if p.err = a.hardenOne(r, k); p.err != nil {
			return
		}
		if p.st, p.err = a.fetchStatus(r.ip); p.err != nil {
			p.err = errors.New("no status after the install")
			return
		}
		p.fallback = a.jumpOK(p.st["uplink_ip"])
	})
	failed := false
	for i, r := range list {
		p, st := probes[i], probes[i].st
		switch {
		case p.err != nil:
			say("%s: %s - %v", r.name, fail.Render("NOT OK"), p.err)
			failed = true
		case p.fallback && st.kitHooks():
			say("%s: hardened (kit %s, ntp offset %ss, fallback via %s -> %s ok)", r.name, st["kit_version"], st["ntp_offset"],
				a.cfg.Jump.Host, st["uplink_ip"])
			if st["netconf"] == "pending" {
				say("%s: Wi-Fi country / IPv6 layout are being applied in the background; its uplink drops for a moment. "+
					"Check with: fleet status %s  in two minutes.", r.name, strings.TrimPrefix(r.name, a.cfg.Prefix))
			}
			a.remember(r.name, st)
		default:
			say("%s: %s - fallback=%s cron=%s rc_local=%s keep=%s", r.name, fail.Render("NOT OK"),
				yesNo(p.fallback, "ok", "NO"), st["cron"], st["rc_local"], st["keep"])
			failed = true
		}
	}
	if failed {
		return errReported
	}
	return nil
}
