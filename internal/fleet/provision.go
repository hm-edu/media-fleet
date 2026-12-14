package fleet

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type provisionOpts struct {
	mac, pskFile, passwordFile, authkeyFile, tags, host string
	flash, force                                        bool
}

var (
	macPattern    = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)
	numberPattern = regexp.MustCompile(`^[0-9]+$`)
)

// shellQuote makes a value safe to put into a shell script.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// readSecret takes a secret from the first line of a file, or asks for it.
func readSecret(file, what string) (string, error) {
	if file == "" {
		return askSecret(what)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimRight(line, "\r"), nil
}

// lineWriter hands output on line by line as it arrives.
type lineWriter struct {
	mu   sync.Mutex
	buf  []byte
	line func(string)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.line(strings.TrimRight(string(w.buf[:i]), "\r"))
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.line(string(w.buf))
		w.buf = nil
	}
}

// provisionFlash: the router answers but does not run the fleet image.
func (a *app) provisionFlash(lan dialer, host string) error {
	path, sum, err := a.imageFile()
	if err != nil {
		return err
	}
	img, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := upload(lan, img, sum); err != nil {
		return err
	}
	step("flash, settings wiped")
	capture(lan, "sysupgrade -n "+remoteImage, nil)
	for i := 0; i < 12; i++ {
		if _, err := capture(lan, "true", nil); err != nil {
			break
		}
		time.Sleep(5 * time.Second)
	}
	for i := 0; i < 40; i++ {
		time.Sleep(10 * time.Second)
		if out, _ := capture(lan, "[ -x /usr/share/hm-fleet/hm-fleet ] && echo yes", nil); strings.TrimSpace(out) == "yes" {
			ok("fleet image is running")
			time.Sleep(20 * time.Second) // let the first boot finish
			return nil
		}
	}
	return bad("router did not come back on " + host)
}

// cmdProvision turns a router that runs (or gets) the fleet image and is
// reachable on its LAN port into a verified member of the fleet.
func (a *app) cmdProvision(arg string, o provisionOpts) error {
	n := strings.TrimPrefix(arg, a.cfg.Prefix)
	if !numberPattern.MatchString(n) {
		return fmt.Errorf("router number expected, got %q", arg)
	}
	name := a.cfg.Prefix + n
	mac := strings.ToLower(o.mac)
	if mac != "" && !macPattern.MatchString(mac) {
		return fmt.Errorf("not a MAC address: %s", o.mac)
	}
	if !tagsPattern.MatchString(o.tags) {
		return fmt.Errorf("--tags %q: expected tag:a or tag:a,tag:b", o.tags)
	}
	ssid := a.cfg.Provision.SSID
	if ssid == "" {
		return fmt.Errorf("provision.ssid (the Wi-Fi the routers use as uplink) is not set in %s", rel(a.path(confFile)))
	}
	k, err := a.stageKit()
	if err != nil {
		return err
	}
	lan := func() (*ssh.Client, error) { return a.dialLAN(o.host) }
	say("%s", head.Render(fmt.Sprintf("== %s via %s", name, o.host)))

	step("log in on the LAN port")
	if _, err := capture(lan, "true", nil); err != nil {
		bad(fmt.Sprintf("no SSH login as root@%s", o.host))
		say("  Is this machine cabled to a LAN port of the router? It has to run the fleet image or plain")
		say("  OpenWrt without a root password; one that has a password must know your key (%s).", a.cfg.SSHKey)
		return errReported
	}
	ok("")

	out, _ := capture(lan, `. /etc/openwrt_release; echo "release=$DISTRIB_RELEASE"; echo "board=$(cat /tmp/sysinfo/board_name)"
		echo "image=$([ -x /usr/share/hm-fleet/hm-fleet ] && echo fleet || echo other)"`, nil)
	info := parseStatus(out)
	step("device")
	if info["board"] != fw.board() {
		return bad(fmt.Sprintf("this is a '%s', not a %s - refusing to touch it", info["board"], fw.board()))
	}
	ok(fmt.Sprintf("%s, OpenWrt %s, %s image", info["board"], info["release"], info["image"]))
	if info["image"] != "fleet" || info["release"] != fw.Version {
		if !o.flash {
			return fmt.Errorf("the router does not run the fleet image for OpenWrt %s. Run this again with --flash to flash it first", fw.Version)
		}
		if err := a.provisionFlash(lan, o.host); err != nil {
			return err
		}
	}

	step("install current kit")
	// relayd stays away from this machine while the LAN bridge and its DHCP server exist
	hold := "mkdir -p /tmp/hm-fleet && touch /tmp/hm-fleet/hold-relayd && "
	if out, err := captureAll(lan, kitInstallCommand(hold), bytes.NewReader(k.tar())); err != nil {
		return bad(strings.TrimSpace(err.Error() + " " + out))
	}
	ok("")

	out, _ = capture(lan, `for p in /sys/class/ieee80211/*; do iw phy "${p##*/}" channels 2>/dev/null | grep -q "5180 MHz" && { echo "hwmac=$(cat "$p/macaddress")"; break; }; done
		echo "rootpw=$(awk -F: '$1=="root"{print ($2==""?"EMPTY":"set")}' /etc/shadow)"
		js="$(tailscale status --json 2>/dev/null)"; echo "ts=$(echo "$js" | jsonfilter -e "@.BackendState")"
		echo "tsname=$(echo "$js" | jsonfilter -e "@.Self.DNSName" | cut -d. -f1)"`, nil)
	info = parseStatus(out)
	if mac == "" {
		mac = strings.ToLower(info["hwmac"])
	}
	if !macPattern.MatchString(mac) {
		return errors.New("could not read the router's 5 GHz MAC address - pass --mac")
	}
	step("station MAC")
	if hw := strings.ToLower(info["hwmac"]); mac != hw {
		ok(mac + ", hardware: " + hw)
	} else {
		ok(mac)
	}

	onTailnet := info["ts"] == "Running"
	if !onTailnet && !o.force {
		peers, _ := a.peers()
		for _, p := range peers {
			if p.name == name {
				return fmt.Errorf("%s already exists on the tailnet (online: %v). Remove the old machine in the Tailscale admin console, "+
					"then run this again (or --force)", name, p.online)
			}
		}
	}

	say("")
	say("  %s has to be allowed on %s. Its key goes in next.", mac, ssid)
	psk, err := readSecret(o.pskFile, fmt.Sprintf("Wi-Fi key of %s for %s", ssid, mac))
	if err != nil {
		return err
	}
	if len(psk) < 8 || len(psk) > 63 {
		return fmt.Errorf("a WPA2 key has 8-63 characters, this one has %d", len(psk))
	}
	password := ""
	if o.passwordFile != "" || info["rootpw"] == "EMPTY" {
		if password, err = readSecret(o.passwordFile, "New root password for the router"); err != nil {
			return err
		}
		if o.passwordFile == "" {
			again, err := askSecret("The same password again")
			if err != nil {
				return err
			}
			if again != password {
				return errors.New("passwords differ")
			}
		}
		if len(password) < 8 {
			return errors.New("the root password needs at least 8 characters")
		}
	}
	authkey := ""
	if !onTailnet && o.authkeyFile != "" {
		if authkey, err = readSecret(o.authkeyFile, "Tailscale auth key"); err != nil {
			return err
		}
	}
	say("")

	var script bytes.Buffer
	for _, kv := range [][2]string{{"NAME", name}, {"MAC", mac}, {"SSID", ssid}, {"PSK", psk}, {"PW", password},
		{"AUTHKEY", authkey}, {"TAGS", o.tags}} {
		fmt.Fprintf(&script, "%s=%s\n", kv[0], shellQuote(kv[1]))
	}
	script.Write(asset("provision/uplink.sh"))
	// line by line as it comes: a Tailscale login link has to show up at once
	result := status{}
	failed := false
	lines := &lineWriter{line: func(l string) {
		if kv, found := strings.CutPrefix(l, "RESULT "); found {
			if k, v, found := strings.Cut(kv, "="); found {
				result[k] = v
			}
			return
		}
		failed = failed || strings.HasPrefix(l, "PROVISION-FAILED")
		say("  %s", l)
	}}
	exec1(lan, "sh -s", &script, lines, lines)
	lines.flush()
	tsip := result["tsip"]
	if failed || net.ParseIP(tsip) == nil {
		say("")
		say("%s The router still answers on %s; fix the cause and run the same command again.", fail.Render("STOPPED."), o.host)
		return errReported
	}
	if result["tsname"] != name {
		say("  %s the tailnet calls this machine '%s', not '%s' - rename it in the Tailscale admin console",
			warn.Render("NOTE:"), result["tsname"], name)
	}

	step("reachable over tailscale")
	reachable := false
	for i := 0; i < 18 && !reachable; i++ {
		if reachable = a.alive(tsip); !reachable {
			time.Sleep(5 * time.Second)
		}
	}
	if !reachable {
		bad("no Tailscale SSH to " + tsip)
		say("  The LAN address was left in place. Check the machine's tags and the tailnet's SSH policy, then run this again.")
		return errReported
	}
	ok(tsip)

	step("switch to relay mode, reboot")
	// the reboot at its end takes the connection with it: judge by the output
	out, _ = captureAll(a.ts(tsip), "sh -s", bytes.NewReader(asset("provision/relay.sh")))
	if !strings.Contains(out, "RESULT relay=configured") {
		tail := strings.Split(strings.TrimSpace(out), "\n")
		if len(tail) > 2 {
			tail = tail[len(tail)-2:]
		}
		return bad(strings.Join(tail, " "))
	}
	ok("")

	step("back on tailscale")
	for i := 0; i < 12 && a.alive(tsip); i++ {
		time.Sleep(5 * time.Second)
	}
	back := false
	for i := 0; i < 36 && !back; i++ {
		time.Sleep(10 * time.Second)
		back = a.alive(tsip)
	}
	if !back {
		bad("not back after the reboot")
		say("  Try: fleet jump %s   (its uplink address before the reboot)", result["uplink"])
		return errReported
	}
	ok("")

	step("fleet checks")
	st, err := a.postcheck(tsip, mac)
	if err != nil {
		return err
	}
	ok(healthLine(st))
	a.remember(name, st)
	step("fallback via " + a.cfg.Jump.Host)
	if !a.jumpOK(st["uplink_ip"]) {
		return bad("dropbear on " + st["uplink_ip"] + " not reachable with your key")
	}
	ok(st["uplink_ip"] + ", your key")
	say("")
	say("%s is provisioned. Plug a device into it and check that it gets an address from the network behind %s.", name, ssid)
	return nil
}
