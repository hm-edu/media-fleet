package fleet

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const remoteImage = "/tmp/fleet-image.bin"

var offsetPattern = regexp.MustCompile(`^[-+0-9.]+$`)

// problems lists what is not yet as it has to be after an upgrade or a
// provisioning; empty when the router is a healthy member of the fleet.
func (s status) problems(wantMAC string) string {
	var why []string
	add := func(cond bool, text string) {
		if cond {
			why = append(why, text)
		}
	}
	add(s["release"] != fw.Version, "release="+s["release"])
	add(s["ts_state"] != "Running" || s["ts_online"] != "true", "tailscale="+s["ts_state"])
	add(s["ts_health"] != "", "ts_health="+s["ts_health"])
	add(s["ts_init_nologs"] != "0", "tailscale-init-still-has-nologs")
	off, err := strconv.ParseFloat(s["ntp_offset"], 64)
	add(!offsetPattern.MatchString(s["ntp_offset"]) || err != nil || off > 2 || off < -2, "ntp_offset="+s["ntp_offset"])
	add(s["relayd_patched"] != "yes", "relayd-not-patched")
	add(s["relayd_running"] != "yes", "relayd-not-running")
	add(!s.kitHooks(), "kit-hooks")
	add(s["sta_mac"] != wantMAC, "mac-changed:"+s["sta_mac"])
	add(s["last_check"] == "never", "watchdog-not-run-yet")
	return strings.Join(why, " ")
}

// postcheck polls a router until every condition holds or four minutes pass.
func (a *app) postcheck(ip, wantMAC string) (status, error) {
	var st status
	why := ""
	for i := 0; i < 24; i++ {
		var err error
		if st, err = a.fetchStatus(ip); err != nil {
			why = "unreachable"
		} else if why = st.problems(wantMAC); why == "" {
			return st, nil
		}
		time.Sleep(10 * time.Second)
	}
	return st, bad(why)
}

func healthLine(st status) string {
	return fmt.Sprintf("release %s, tailscale %s, ntp %ss, relayd patched", st["release"], st["ts_version"], st["ntp_offset"])
}

// backupComplete: a readable archive holding both the Wi-Fi configuration
// and the Tailscale identity.
func backupComplete(data []byte) bool {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return false
	}
	tr := tar.NewReader(gz)
	wireless, tailscale := false, false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return wireless && tailscale
		}
		if err != nil {
			return false
		}
		wireless = wireless || strings.HasSuffix(h.Name, "etc/config/wireless")
		tailscale = tailscale || strings.HasSuffix(h.Name, "etc/tailscale/tailscaled.state")
	}
}

// upload puts the image on a router and has the router check it.
func upload(dial dialer, img []byte, sum string) error {
	step("upload image")
	_, err := capture(dial, "cat > "+remoteImage, bytes.NewReader(img))
	remote, _ := capture(dial, "sha256sum "+remoteImage+" | cut -c1-64", nil)
	if err != nil || strings.TrimSpace(remote) != sum {
		capture(dial, "rm -f "+remoteImage, nil)
		return bad("checksum mismatch")
	}
	ok("sha256 matches")
	step("image accepted by device")
	if _, err := capture(dial, "sysupgrade -T "+remoteImage, nil); err != nil {
		capture(dial, "rm -f "+remoteImage, nil)
		return bad("sysupgrade -T rejected the image")
	}
	ok("")
	return nil
}

func (a *app) upgradeOne(r router, img []byte, sum string, k kit, checkOnly bool) error {
	jump := a.cfg.Jump.Host
	say("")
	say("%s", head.Render(fmt.Sprintf("== %s (%s)", r.name, r.ip)))

	step("kit + settings")
	if err := a.hardenOne(r, k); err != nil {
		return bad(err.Error())
	}
	pre, err := a.fetchStatus(r.ip)
	if err != nil {
		return bad("no status after the kit install")
	}
	ok("kit " + pre["kit_version"])
	oldRelease, oldMAC, uplink := pre["release"], pre["sta_mac"], pre["uplink_ip"]
	hostsBefore, _ := strconv.Atoi(pre["relayed_hosts"])
	a.remember(r.name, pre)

	step("fallback via " + jump)
	if !a.jumpOK(uplink) {
		return bad("cannot reach " + uplink + " with your key - not flashing without a way back in")
	}
	ok(uplink + ", your key")

	step("station MAC pinned")
	if oldMAC == "" || pre["sta_mac_pinned"] != oldMAC {
		return bad(fmt.Sprintf("pinned='%s' actual='%s'", pre["sta_mac_pinned"], oldMAC))
	}
	ok(oldMAC)

	step("tailscale healthy before")
	if pre["ts_state"] != "Running" {
		return bad(pre["ts_state"])
	}
	ok(pre["ts_version"])

	step("config backup")
	if err := os.MkdirAll(a.path(backupDir), 0o700); err != nil {
		return bad(err.Error())
	}
	os.Chmod(a.path(backupDir), 0o700)
	backup := fmt.Sprintf("%s-%s-from-%s.tar.gz", r.name, time.Now().Format("20060102-150405"), oldRelease)
	var cfg bytes.Buffer
	err = exec1(a.ts(r.ip), "sysupgrade -b /tmp/.cfg.tgz >/dev/null 2>&1 && cat /tmp/.cfg.tgz; rm -f /tmp/.cfg.tgz", nil, &cfg, nil)
	if err != nil || !backupComplete(cfg.Bytes()) {
		return bad("backup incomplete")
	}
	if err := os.WriteFile(a.path(backupDir, backup), cfg.Bytes(), 0o600); err != nil {
		return bad(err.Error())
	}
	ok(backup)

	if err := upload(a.ts(r.ip), img, sum); err != nil {
		return err
	}
	if checkOnly {
		a.rsh(r.ip, "rm -f "+remoteImage, nil)
		say("  ready to be upgraded from %s to %s; nothing was flashed.", oldRelease, fw.Version)
		return nil
	}

	step(fmt.Sprintf("flash (%s -> %s)", oldRelease, fw.Version))
	// 23.05 named the radios platform/<x>.wifi, 24.10+ platform/soc/<x>.wifi; the
	// new system must find its uplink radio, so fix the path in the config that
	// is carried over. Restored if sysupgrade refuses to start.
	out, _ := captureAll(a.ts(r.ip), `
		case "$(. /etc/openwrt_release; echo "$DISTRIB_RELEASE")" in 2[0-3].*)
			cp /etc/config/wireless /tmp/wireless.pre
			grep -q "platform/soc/" /etc/config/wireless ||
				sed -i "/option path/s#platform/\([0-9a-f]*\.wifi\)#platform/soc/\1#" /etc/config/wireless ;;
		esac
		sysupgrade -v `+remoteImage+`; rc=$?
		[ $rc -ne 0 ] && [ -f /tmp/wireless.pre ] && cp /tmp/wireless.pre /etc/config/wireless
		exit $rc`, nil)
	logFile := a.path(logDir, r.name+"-sysupgrade.log")
	os.MkdirAll(a.path(logDir), 0o755)
	os.WriteFile(logFile, []byte(out), 0o644)
	started := time.Now()
	down := false
	for i := 0; i < 12 && !down; i++ {
		if down = !a.alive(r.ip); !down {
			time.Sleep(5 * time.Second)
		}
	}
	if !down {
		return bad("router never went down - see " + rel(logFile))
	}
	ok("router went down")

	step("back on tailscale")
	up := ""
	for i := 1; i <= 60 && up != "ts"; i++ {
		time.Sleep(10 * time.Second)
		if a.alive(r.ip) {
			up = "ts"
		} else if i >= 24 && i%6 == 0 {
			// after 4 minutes look for it on the fallback path as well
			if _, err := a.jumpAddress(r.name); err == nil {
				up = "jump"
			}
		}
	}
	switch up {
	case "ts":
		ok(fmt.Sprintf("%ds", int(time.Since(started).Seconds())))
	case "jump":
		bad("alive on the network but NOT on tailscale")
		say("  diagnostics via %s:", jump)
		diag, _ := a.jumpTo(r.name, kitRemote+" status; logread | grep -i tailscale | tail -n 15")
		say("    %s", strings.ReplaceAll(strings.TrimRight(diag, "\n"), "\n", "\n    "))
		return errReported
	default:
		return bad("not reachable by tailscale or via " + jump)
	}

	step("post-upgrade checks")
	post, err := a.postcheck(r.ip, oldMAC)
	if err != nil {
		return err
	}
	ok(healthLine(post))
	a.remember(r.name, post)

	step("fallback after upgrade")
	if _, err := a.jumpAddress(r.name); err != nil {
		return bad("dropbear with your key not reachable")
	}
	ok("")

	step("devices behind the router")
	if hostsBefore > 0 && post["relayed_hosts"] == "0" {
		time.Sleep(60 * time.Second)
		if again, err := a.fetchStatus(r.ip); err == nil {
			post = again
		}
	}
	hostsNow, _ := strconv.Atoi(post["relayed_hosts"])
	say("%d now, %d before", hostsNow, hostsBefore)
	if hostsBefore > 0 && hostsNow == 0 {
		say("  %s relayd forwards no hosts yet - check the attached devices", warn.Render("WARNING:"))
		return errReported
	}
	return nil
}

func (a *app) cmdUpgrade(args []string, checkOnly bool) error {
	list, err := a.targets(args)
	if err != nil {
		return err
	}
	path, sum, err := a.imageFile()
	if err != nil {
		return err
	}
	img, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	k, err := a.stageKit()
	if err != nil {
		return err
	}
	say("image %s", rel(path))
	for done, r := range list {
		if err := a.upgradeOne(r, img, sum, k, checkOnly); err != nil {
			say("")
			say("%s at %s after %d of %d routers. Nothing further was flashed.", fail.Render("STOPPED"), r.name, done, len(list))
			return errReported
		}
	}
	say("")
	what := fmt.Sprintf("all %d routers", len(list))
	if len(list) == 1 {
		what = list[0].name
	}
	if checkOnly {
		say("%s: ready for the upgrade.", what)
	} else {
		say("%s: upgraded and verified.", what)
	}
	return nil
}
