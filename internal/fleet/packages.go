package fleet

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// pkgWhen turns the kit's cron line into something readable:
// "7 3 * * 1" -> "Mon 03:07".
func pkgWhen(cron string) string {
	f := strings.Fields(cron)
	if len(f) < 5 {
		return "off"
	}
	m, err1 := strconv.Atoi(f[0])
	h, err2 := strconv.Atoi(f[1])
	d, err3 := strconv.Atoi(f[4])
	if err1 != nil || err2 != nil || err3 != nil || d < 0 || d > 7 {
		return cron
	}
	return fmt.Sprintf("%s %02d:%02d", []string{"Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}[d], h, m)
}

// stableRelease asks the OpenWrt project for its current stable release.
func stableRelease() string {
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get("https://downloads.openwrt.org/.versions.json")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var v struct {
		Stable string `json:"stable_version"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&v) != nil {
		return ""
	}
	return v.Stable
}

// pkgReport is what a router says about its packages.
type pkgReport struct {
	st          status
	unreachable bool
	noIndex     bool
	pending     [][2]string // name, "old -> new"
}

func (a *app) pkgReport(ip string) pkgReport {
	out, err := a.rsh(ip, `
		apk update >/dev/null 2>&1 || echo index=unreachable
		apk upgrade --simulate 2>/dev/null | sed -n "s/^.*Upgrading \([^ ]*\) (\(.*\))$/pending=\1 \2/p"
		[ -x `+kitRemote+` ] && `+kitRemote+` status | grep -E "^(kit_version|pkg_auto|pkg_cron|pkg_last|ts_state|ts_online)="`, nil)
	r := pkgReport{st: parseStatus(out)}
	r.unreachable = err != nil && strings.TrimSpace(out) == ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "index=unreachable" {
			r.noIndex = true
		}
		if rest, found := strings.CutPrefix(line, "pending="); found {
			name, versions, _ := strings.Cut(rest, " ")
			r.pending = append(r.pending, [2]string{name, versions})
		}
	}
	return r
}

func (a *app) cmdPackages(args []string, now bool) error {
	if len(args) == 0 {
		args = []string{"all"}
	}
	list, err := a.targets(args)
	if err != nil {
		return err
	}

	switch stable := stableRelease(); {
	case stable == "":
		say("OpenWrt: could not ask downloads.openwrt.org for the current release (this fleet flashes %s)", fw.Version)
	case stable == fw.Version:
		say("OpenWrt: this fleet flashes %s, the current stable release", fw.Version)
	case released():
		say("OpenWrt: %s is out, this fleet flashes %s -> look for a newer release of fleet", stable, fw.Version)
	default:
		say("OpenWrt: %s is out, this fleet flashes %s -> set openwrt.version in image/firmware.yaml, fleet build, fleet upgrade <routers>",
			stable, fw.Version)
	}
	say("")

	if now {
		for _, r := range list {
			step(r.name)
			if _, err := a.jumpTo(r.name, kitRemote+" pkg-upgrade"); err != nil {
				return bad("could not run it via " + a.cfg.Jump.Host)
			}
			var st status
			for i := 0; i < 6; i++ {
				if st, err = a.fetchStatus(r.ip); err == nil && st["ts_state"] == "Running" {
					break
				}
				time.Sleep(10 * time.Second)
			}
			if st["ts_state"] != "Running" || st["ts_online"] != "true" || st["ts_health"] != "" || st["ts_init_nologs"] != "0" {
				bad("tailscale not healthy afterwards - stopping here; look with: fleet jump " + strings.TrimPrefix(r.name, a.cfg.Prefix))
				return errReported
			}
			ok(st["pkg_last"])
		}
		return nil
	}

	reports := make([]pkgReport, len(list))
	each(list, func(i int, r router) { reports[i] = a.pkgReport(r.ip) })
	w := a.nameWidth(list)
	for i, r := range list {
		rep := reports[i]
		if rep.unreachable {
			say("%s: %s", r.name, fail.Render("unreachable"))
			continue
		}
		auto, hasAuto := rep.st["pkg_auto"]
		if !hasAuto {
			say("%s: kit %s has no package upgrades yet -> fleet harden %s", r.name, rep.st["kit_version"],
				strings.TrimPrefix(r.name, a.cfg.Prefix))
			continue
		}
		schedule := "off"
		if auto != "" {
			schedule = auto + ", " + pkgWhen(rep.st["pkg_cron"])
		}
		last := strings.TrimSpace(rep.st["pkg_last"])
		if last == "" {
			last = "never"
		}
		say("%-*s auto: %-22s last run: %s", w, r.name, schedule, last)
		if rep.noIndex {
			say("    %s", warn.Render("package index not reachable from the router"))
		}
		var weekly, image []string
		for _, p := range rep.pending {
			if strings.Contains(" "+auto+" ", " "+p[0]+" ") {
				weekly = append(weekly, fmt.Sprintf("%s (%s)", p[0], p[1]))
			} else {
				image = append(image, p[0])
			}
		}
		if len(weekly) > 0 {
			say("    upgrades in its next weekly run: %s", strings.Join(weekly, ", "))
		}
		if len(image) > 0 {
			say("    newer in the feeds, comes with the next image: %s", strings.Join(image, ", "))
		}
	}
	return nil
}
