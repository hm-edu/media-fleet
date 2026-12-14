package fleet

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

// Where the kit lives on a router.
const kitRemote = "/etc/hm-fleet/hm-fleet"

const connectTimeout = 15 * time.Second

// There are three ways to a router, all as root:
//
//   - Tailscale SSH to its tailnet address: the tailnet authenticates you,
//     no key is involved.
//   - The fallback: dropbear on its uplink address, reached through the jump
//     host, with your own key. The key never leaves this machine.
//   - The LAN port of a new router, before it has an uplink.
//
// Host keys are not checked on any of them. Tailnet addresses are bound to
// their machine by the tailnet itself; uplink addresses are DHCP leases that
// move between routers; and 192.168.1.1 is a different device every time.

func sshConfig(user string, auth ...ssh.AuthMethod) *ssh.ClientConfig {
	return &ssh.ClientConfig{
		User:            user,
		Auth:            auth,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		// Tailscale SSH in "check" mode shows its login link this way
		BannerCallback: ssh.BannerDisplayStderr(),
		Timeout:        connectTimeout,
	}
}

// within gives up on a connection attempt that hangs.
func within[T any](d time.Duration, what string, f func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := f()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-time.After(d):
		var zero T
		return zero, fmt.Errorf("%s: no answer within %s", what, d)
	}
}

// handshake turns a network connection into an SSH client.
func handshake(nc net.Conn, addr string, cfg *ssh.ClientConfig, wait time.Duration) (*ssh.Client, error) {
	nc.SetDeadline(time.Now().Add(wait))
	c, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if err != nil {
		nc.Close()
		return nil, err
	}
	nc.SetDeadline(time.Time{})
	return ssh.NewClient(c, chans, reqs), nil
}

func dialDirect(host string, cfg *ssh.ClientConfig, wait time.Duration) (*ssh.Client, error) {
	addr := net.JoinHostPort(host, "22")
	nc, err := net.DialTimeout("tcp", addr, cfg.Timeout)
	if err != nil {
		return nil, err
	}
	return handshake(nc, addr, cfg, wait)
}

// dialTS: Tailscale SSH straight to a tailnet address. A first login in
// "check" mode waits for you to open a link, hence the long handshake limit.
func (a *app) dialTS(user, ip string) (*ssh.Client, error) {
	return dialDirect(ip, sshConfig(user), 2*time.Minute)
}

// jumpClient is the connection to the jump host, shared by every hop made
// through it.
func (a *app) jumpClient() (*ssh.Client, error) {
	a.jumpMu.Lock()
	defer a.jumpMu.Unlock()
	if a.jump != nil {
		return a.jump, nil
	}
	ip := a.jumpIP()
	if ip == "" {
		return nil, fmt.Errorf("jump host %s not found on the tailnet", a.cfg.Jump.Host)
	}
	// Tailscale SSH needs no key; a jump host with an ordinary sshd gets yours.
	c, err := dialDirect(ip, sshConfig(a.cfg.Jump.User, ssh.PublicKeysCallback(a.signers)), 2*time.Minute)
	if err != nil {
		return nil, fmt.Errorf("no login as %s@%s (%s): %v", a.cfg.Jump.User, a.cfg.Jump.Host, ip, err)
	}
	a.jump = c
	return c, nil
}

func (a *app) dropJump(c *ssh.Client) {
	a.jumpMu.Lock()
	defer a.jumpMu.Unlock()
	if a.jump == c {
		a.jump = nil
	}
	c.Close()
}

func clientAlive(c *ssh.Client) bool {
	_, err := within(5*time.Second, "keepalive", func() (bool, error) {
		_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
		return err == nil, err
	})
	return err == nil
}

// dialJump: dropbear on an uplink address, through the jump host.
func (a *app) dialJump(ip string, auth ...ssh.AuthMethod) (*ssh.Client, error) {
	if len(auth) == 0 {
		auth = []ssh.AuthMethod{ssh.PublicKeysCallback(a.signers)}
	}
	addr := net.JoinHostPort(ip, "22")
	for attempt := 0; ; attempt++ {
		jc, err := a.jumpClient()
		if err != nil {
			return nil, err
		}
		nc, err := within(connectTimeout, addr+" via "+a.cfg.Jump.Host, func() (net.Conn, error) { return jc.Dial("tcp", addr) })
		if err != nil {
			// a jump connection that died since its last use gets one new attempt
			if attempt == 0 && !clientAlive(jc) {
				a.dropJump(jc)
				continue
			}
			return nil, err
		}
		return handshake(nc, addr, sshConfig("root", auth...), connectTimeout)
	}
}

// dialLAN: a router on the cable. A fresh image has no root password and
// lets root in as it is; one that has the kit takes your key.
func (a *app) dialLAN(host string) (*ssh.Client, error) {
	cfg := sshConfig("root", ssh.PublicKeysCallback(a.signers))
	cfg.Timeout = 10 * time.Second
	return dialDirect(host, cfg, cfg.Timeout)
}

// watch closes a connection whose other end has stopped answering, so a
// command on a router that reboots or loses its uplink returns.
func watch(c *ssh.Client) (stop func()) {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
			}
			answered := make(chan error, 1)
			go func() {
				_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
				answered <- err
			}()
			select {
			case err := <-answered:
				if err != nil {
					c.Close()
					return
				}
			case <-time.After(15 * time.Second):
				c.Close()
				return
			case <-done:
				return
			}
		}
	}()
	return func() { close(done) }
}

// exec runs one command over a connection made for it.
func exec1(dial dialer, command string, stdin io.Reader, stdout, stderr io.Writer) error {
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	defer watch(c)()
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()
	s.Stdin, s.Stdout, s.Stderr = stdin, stdout, stderr
	return s.Run(command)
}

// capture runs a command and returns its stdout; stderr is dropped, callers
// decide by the error.
func capture(dial dialer, command string, stdin io.Reader) (string, error) {
	var out bytes.Buffer
	err := exec1(dial, command, stdin, &out, nil)
	return out.String(), err
}

// captureAll is capture with stderr folded into the output.
func captureAll(dial dialer, command string, stdin io.Reader) (string, error) {
	var out lockedBuffer
	err := exec1(dial, command, stdin, &out, &out)
	return out.String(), err
}

func (a *app) ts(ip string) dialer {
	return func() (*ssh.Client, error) { return a.dialTS("root", ip) }
}

func (a *app) via(ip string) dialer {
	return func() (*ssh.Client, error) { return a.dialJump(ip) }
}

// rsh runs a command on a router over Tailscale SSH.
func (a *app) rsh(ip, command string, stdin io.Reader) (string, error) {
	return capture(a.ts(ip), command, stdin)
}

func (a *app) alive(ip string) bool {
	_, err := a.rsh(ip, "true", nil)
	return err == nil
}

// jsh runs a command on a router's uplink address via the jump host.
func (a *app) jsh(ip, command string) (string, error) {
	return capture(a.via(ip), command, nil)
}

func (a *app) jumpOK(ip string) bool {
	if ip == "" {
		return false
	}
	_, err := a.jsh(ip, "true")
	return err == nil
}

// uplinkCandidates lists the addresses to try for a router on the fallback
// path: the last known one, then every address the jump host currently sees
// for the router's MAC. relayd answers ARP for the devices behind it, so
// several addresses share that MAC.
func (a *app) uplinkCandidates(name string) []string {
	known, found := a.lookup(name)
	if !found {
		return nil
	}
	ips := []string{known.ip}
	out, _ := capture(a.jumpClientFresh, "ip -4 neigh show", nil)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] == known.ip {
			continue
		}
		for _, w := range f[1:] {
			if strings.EqualFold(w, known.mac) {
				ips = append(ips, f[0])
				break
			}
		}
	}
	return ips
}

// jumpClientFresh is a connection of its own to the jump host, for running a
// command there (exec1 closes what it is given).
func (a *app) jumpClientFresh() (*ssh.Client, error) {
	ip := a.jumpIP()
	if ip == "" {
		return nil, fmt.Errorf("jump host %s not found on the tailnet", a.cfg.Jump.Host)
	}
	return dialDirect(ip, sshConfig(a.cfg.Jump.User, ssh.PublicKeysCallback(a.signers)), 2*time.Minute)
}

var errNoPath = errors.New("no known address answers")

// jumpAddress returns the first candidate address that is an OpenWrt machine
// accepting your key.
func (a *app) jumpAddress(name string) (string, error) {
	for _, ip := range a.uplinkCandidates(name) {
		if _, err := a.jsh(ip, "grep -q . /etc/openwrt_release"); err == nil {
			return ip, nil
		}
	}
	return "", errNoPath
}

// jumpTo runs a command on a router by name over the fallback path.
func (a *app) jumpTo(name, command string) (string, error) {
	ip, err := a.jumpAddress(name)
	if err != nil {
		return "", err
	}
	return captureAll(a.via(ip), command, nil)
}

// fetchStatus asks a router for its key=value health summary. Routers
// without the kit answer with the few values that can be had without it.
func (a *app) fetchStatus(ip string) (status, error) {
	out, err := a.rsh(ip, `
		if [ -x `+kitRemote+` ]; then `+kitRemote+` status
		else . /etc/openwrt_release; echo kit_version=none; echo release=$DISTRIB_RELEASE
			echo ts_version=$(tailscale version 2>/dev/null | head -n1)
			echo ts_state=$(tailscale status --json 2>/dev/null | jsonfilter -e '@.BackendState')
			echo uplink_ip=$(ip route | sed -n 's/^default .* src \([0-9.]*\).*/\1/p' | head -n1)
			echo sta_mac=$(cat /sys/class/net/phy*-sta*/address 2>/dev/null | head -n1)
			echo root_password=$(awk -F: '$1=="root"{print ($2==""?"EMPTY":"set")}' /etc/shadow)
		fi`, nil)
	return parseStatus(out), err
}

// status is the key=value output of "hm-fleet status".
type status map[string]string

func parseStatus(out string) status {
	s := status{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, found := strings.Cut(strings.TrimRight(line, "\r"), "="); found {
			if _, dup := s[k]; !dup {
				s[k] = v
			}
		}
	}
	return s
}

// kitHooks: the three places that start the kit are all in place.
func (s status) kitHooks() bool {
	return s["cron"] == "ok" && s["rc_local"] == "ok" && s["keep"] == "ok"
}

// kitInstallCommand is run on a router with the kit tarball on stdin.
// before: extra commands that have to succeed first.
func kitInstallCommand(before string) string {
	return `rm -rf /tmp/hm-fleet-kit && mkdir -p /tmp/hm-fleet-kit && ` + before + `tar -C /tmp/hm-fleet-kit -xf - &&
		sh /tmp/hm-fleet-kit/hm-fleet install >/dev/null; rc=$?; rm -rf /tmp/hm-fleet-kit; exit $rc`
}

// ------------------------------------------------ shell, commands ----

// passThrough runs a command with this program's input and output streams
// and turns the remote exit status into this program's.
func passThrough(dial dialer, command string) error {
	err := exec1(dial, command, os.Stdin, os.Stdout, os.Stderr)
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		return exitError{ee.ExitStatus()}
	}
	return err
}

// shell opens an interactive login shell.
func shell(dial dialer) error {
	in, out := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	if !term.IsTerminal(in) || !term.IsTerminal(out) {
		return errors.New("an interactive shell needs a terminal - give a command to run instead")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	defer c.Close()
	defer watch(c)()
	s, err := c.NewSession()
	if err != nil {
		return err
	}
	defer s.Close()

	restore, err := rawTerminal()
	if err != nil {
		return err
	}
	defer restore()
	w, h, err := term.GetSize(out)
	if err != nil {
		w, h = 80, 24
	}
	termType := os.Getenv("TERM")
	if termType == "" {
		termType = "xterm-256color"
	}
	if err := s.RequestPty(termType, h, w, ssh.TerminalModes{}); err != nil {
		return err
	}
	s.Stdin, s.Stdout, s.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := s.Shell(); err != nil {
		return err
	}
	// follow the size of the window
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if nw, nh, err := term.GetSize(out); err == nil && (nw != w || nh != h) {
					w, h = nw, nh
					s.WindowChange(h, w)
				}
			}
		}
	}()
	err = s.Wait()
	var ee *ssh.ExitError
	if errors.As(err, &ee) {
		restore()
		return exitError{ee.ExitStatus()}
	}
	var missing *ssh.ExitMissingError
	if errors.As(err, &missing) {
		return nil
	}
	return err
}

func (a *app) cmdSSH(args []string) error {
	list, err := a.targets(args[:1])
	if err != nil {
		return err
	}
	if len(args) == 1 {
		return shell(a.ts(list[0].ip))
	}
	return passThrough(a.ts(list[0].ip), strings.Join(args[1:], " "))
}

func (a *app) cmdJump(args []string) error {
	ip := args[0]
	if net.ParseIP(ip) == nil {
		name := a.routerName(ip)
		if _, found := a.lookup(name); !found {
			return fmt.Errorf("no known uplink address for %s (%s)", name, rel(a.path(routersFile)))
		}
		var err error
		if ip, err = a.jumpAddress(name); err != nil {
			return fmt.Errorf("%s does not answer on any known address via %s", name, a.cfg.Jump.Host)
		}
	}
	if len(args) == 1 {
		return shell(a.via(ip))
	}
	return passThrough(a.via(ip), strings.Join(args[1:], " "))
}

// First contact with a router that is alive on the network but not on the
// tailnet and does not have your key yet: one password prompt, then the kit.
func (a *app) cmdAdopt(args []string) error {
	ip := args[0]
	if net.ParseIP(ip) == nil {
		return fmt.Errorf("%s is not an address (find the router's with: ip neigh on %s)", ip, a.cfg.Jump.Host)
	}
	kit, err := a.stageKit()
	if err != nil {
		return err
	}
	say("installing the kit on %s via %s", ip, a.cfg.Jump.Host)
	var password string
	ask := func() (string, error) {
		if password != "" {
			return password, nil
		}
		var err error
		password, err = askSecret(fmt.Sprintf("root password of %s", ip))
		return password, err
	}
	byPassword := func() (*ssh.Client, error) {
		return a.dialJump(ip, ssh.PasswordCallback(ask),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					var err error
					if answers[i], err = ask(); err != nil {
						return nil, err
					}
				}
				return answers, nil
			}))
	}
	if out, err := captureAll(byPassword, kitInstallCommand(""), bytes.NewReader(kit.tar())); err != nil {
		return fmt.Errorf("kit install on %s failed: %v %s", ip, err, strings.TrimSpace(out))
	}
	say("")
	say("your key now works on %s. state of that router:", ip)
	return passThrough(a.via(ip), kitRemote+` status | grep -E '^(hostname|release|ntp_offset|ts_|relayd_|sta_mac=|root_password)'
		echo '--- tailscale:'; tailscale status 2>&1 | head -n 3
		echo '--- recent log:'; logread | grep -E 'hm-fleet:|tailscaled' | grep -viE 'RTM_|magicsock|netcheck|ssh-' | tail -n 12`)
}
