package fleet

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// quietly runs a command without its report of what it did.
func quietly(f func() error) error {
	stdout := os.Stdout
	defer func() { os.Stdout = stdout }()
	if null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0); err == nil {
		defer null.Close()
		os.Stdout = null
	}
	return f()
}

// The package compiled into fleet has to be the one built from relayd/:
// this fails when the package source was changed without "fleet build".
func TestRelaydPackageMatchesSource(t *testing.T) {
	raw, files, err := relaydPackage()
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) == 0 || !bytes.HasPrefix(files.binary, []byte("\x7fELF")) {
		t.Fatal("no binary in the package")
	}
	if !bytes.Equal(files.init, asset("relayd/files/relay.init")) {
		t.Error("the package's init script is not relayd/files/relay.init")
	}
	if len(files.binarySHA()) != 64 {
		t.Error("bad checksum")
	}
}

func TestUnpackRelaydRejectsOtherData(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte("ADB."), []byte("not a package at all"), append([]byte("ADB.pckg"), make([]byte, 64)...)} {
		if _, err := unpackRelayd(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

// The image is the same for every site.
func TestImageHoldsNothingOfASite(t *testing.T) {
	k, err := genericKit()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range imageInput(k) {
		have[f.name] = true
		if strings.HasSuffix(f.name, "/config") || strings.Contains(f.name, "authorized_keys") {
			t.Errorf("site file in the image: %s", f.name)
		}
	}
	for _, want := range []string{"build.sh", "files/usr/sbin/relayd", "files/etc/init.d/relayd",
		"files/usr/share/hm-fleet/hm-fleet", "files/usr/share/hm-fleet/relayd.apk",
		"files/usr/share/hm-fleet/relayd.bin.sha256", "files/etc/uci-defaults/99-hm-fleet"} {
		if !have[want] {
			t.Errorf("missing from the image input: %s", want)
		}
	}
}

func TestTarRoundTrip(t *testing.T) {
	var in tree
	in.add("a/b/script", 0o755, []byte("#!/bin/sh\n"))
	in.add("top", 0o644, []byte("x"))
	dir := t.TempDir()
	if err := untar(bytes.NewReader(in.tar()), dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "a", "b", "script"))
	if err != nil || string(data) != "#!/bin/sh\n" {
		t.Fatalf("script: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "top")); err != nil {
		t.Fatal(err)
	}
}

func TestUntarRefusesToLeaveTheDirectory(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "../escaped", Mode: 0o644, Size: 1})
	tw.Write([]byte("x"))
	tw.Close()
	dir := t.TempDir()
	if err := untar(&buf, filepath.Join(dir, "in")); err == nil {
		t.Fatal("accepted ../escaped")
	}
	if _, err := os.Stat(filepath.Join(dir, "escaped")); err == nil {
		t.Fatal("file written outside the directory")
	}
}

func TestNaturalLess(t *testing.T) {
	for _, c := range []struct {
		a, b string
		less bool
	}{
		{"router-2", "router-10", true}, {"router-10", "router-2", false}, {"router-9", "router-9", false},
		{"router-09", "router-10", true}, {"a", "b", true}, {"router-1", "router-1a", true},
	} {
		if got := naturalLess(c.a, c.b); got != c.less {
			t.Errorf("naturalLess(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// writeSite creates a site from the template and lets the test change it.
func writeSite(t *testing.T, edit func(yaml string) string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "site")
	if err := quietly(func() error { return cmdInit(dir) }); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		file := filepath.Join(dir, confFile)
		data, _ := os.ReadFile(file)
		if err := os.WriteFile(file, []byte(edit(string(data))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTemplateSiteIsValid(t *testing.T) {
	dir := writeSite(t, nil)
	for _, f := range []string{confFile, keysFile, ".gitignore"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Error(err)
		}
	}
	c, err := loadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if c.Prefix != "router-" || c.Jump.User != "root" || len(c.Router.NTPServers) == 0 || !strings.HasSuffix(c.SSHKey, "id_ed25519") {
		t.Errorf("unexpected settings: %+v", c)
	}
	got := string(c.Router.shell())
	for _, want := range []string{"NTP_SERVERS='0.openwrt.pool.ntp.org 1.openwrt.pool.ntp.org'\n", "MAX_OFFSET='2'\n",
		"AUTO_UPGRADE_PKGS='tailscale'\n", "WIFI_COUNTRY=''\n", "LAN_IPV6=''\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("router config lacks %q:\n%s", want, got)
		}
	}
}

func TestInitKeepsExistingFiles(t *testing.T) {
	dir := writeSite(t, func(string) string { return "prefix: mine-\njump:\n  host: gate\n" })
	if err := quietly(func() error { return cmdInit(dir) }); err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(dir)
	if err != nil || c.Prefix != "mine-" {
		t.Fatalf("settings were overwritten: %+v %v", c, err)
	}
}

func TestConfigIsChecked(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"misspelt setting": func(s string) string { return s + "\nprefx: oops\n" },
		"quote in a value": func(s string) string { return strings.Replace(s, "wifi_country: \"\"", "wifi_country: \"D'\"", 1) },
		"shell in a server": func(s string) string {
			return strings.Replace(s, "ntp_probes: [0.openwrt.pool.ntp.org]", "ntp_probes: [\"a; reboot\"]", 1)
		},
		"bad ipv6 mode": func(s string) string { return strings.Replace(s, "lan_ipv6: \"\"", "lan_ipv6: bridge", 1) },
		"bad tags":      func(s string) string { return strings.Replace(s, "tailscale_tags: \"\"", "tailscale_tags: router", 1) },
		"no jump host":  func(s string) string { return strings.Replace(s, "host: jumphost", "host: \"\"", 1) },
	} {
		before, _ := os.ReadFile(filepath.Join(writeSite(t, nil), confFile))
		if edit(string(before)) == string(before) {
			t.Errorf("%s: the test did not change the template", name)
		}
		if _, err := loadConfig(writeSite(t, edit)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLocalOverridesAndCRLF(t *testing.T) {
	dir := writeSite(t, func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") })
	os.WriteFile(filepath.Join(dir, localConfFile), []byte("ssh_key: ~/keys/mine\r\n"), 0o644)
	c, err := loadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	if c.SSHKey != filepath.Join(home, "keys", "mine") || c.Prefix != "router-" {
		t.Errorf("got %+v", c)
	}
}

func TestAuthorizedKeys(t *testing.T) {
	dir := writeSite(t, nil)
	a := &app{site: dir}
	if _, err := a.authorizedKeys(); err == nil {
		t.Error("a template without keys was accepted")
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub))) + " someone@example"
	os.WriteFile(filepath.Join(dir, keysFile), []byte("# comment\r\n"+key+"\r\n\r\n"), 0o644)
	keys, err := a.authorizedKeys()
	if err != nil || string(keys) != key+"\n" {
		t.Errorf("got %q, %v", keys, err)
	}
	if !a.keyListed(key) || a.keyListed("ssh-ed25519 AAAAother x") {
		t.Error("keyListed is wrong")
	}
	os.WriteFile(filepath.Join(dir, keysFile), []byte("this is not a key\n"), 0o644)
	if _, err := a.authorizedKeys(); err == nil {
		t.Error("accepted a line that is no key")
	}
}

func TestStatusProblems(t *testing.T) {
	healthy := func() status {
		return parseStatus("release=" + fw.Version + "\nts_state=Running\nts_online=true\nts_health=\nts_init_nologs=0\n" +
			"ntp_offset=-0.001\r\nrelayd_patched=yes\nrelayd_running=yes\ncron=ok\nrc_local=ok\nkeep=ok\n" +
			"sta_mac=aa:bb:cc:dd:ee:ff\nlast_check=12\n")
	}
	if why := healthy().problems("aa:bb:cc:dd:ee:ff"); why != "" {
		t.Errorf("healthy router has problems: %s", why)
	}
	for k, v := range map[string]string{"release": "23.05.0", "ts_state": "Stopped", "ts_health": "x", "ts_init_nologs": "1",
		"ntp_offset": "+7.5", "relayd_patched": "no", "relayd_running": "no", "cron": "missing", "last_check": "never"} {
		s := healthy()
		s[k] = v
		if s.problems("aa:bb:cc:dd:ee:ff") == "" {
			t.Errorf("%s=%s not noticed", k, v)
		}
	}
	if healthy().problems("11:22:33:44:55:66") == "" {
		t.Error("changed MAC not noticed")
	}
	if s := healthy(); s["ntp_offset"] != "-0.001" {
		t.Errorf("carriage return kept: %q", s["ntp_offset"])
	}
}

func TestPkgWhen(t *testing.T) {
	for in, want := range map[string]string{"7 3 * * 1": "Mon 03:07", "10 3 * * 0": "Sun 03:10", "": "off", "x y * * z": "x y * * z"} {
		if got := pkgWhen(in); got != want {
			t.Errorf("pkgWhen(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote(`it's $HOME "x"`); got != `'it'\''s $HOME "x"'` {
		t.Error(got)
	}
}

func TestLineWriter(t *testing.T) {
	var got []string
	w := &lineWriter{line: func(l string) { got = append(got, l) }}
	w.Write([]byte("one\r\ntw"))
	w.Write([]byte("o\nthree"))
	w.flush()
	if strings.Join(got, "|") != "one|two|three" {
		t.Error(got)
	}
}

func TestBackupComplete(t *testing.T) {
	archive := func(names ...string) []byte {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, n := range names {
			tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: n, Mode: 0o600, Size: 1})
			tw.Write([]byte("x"))
		}
		tw.Close()
		gz.Close()
		return buf.Bytes()
	}
	if !backupComplete(archive("etc/config/wireless", "etc/tailscale/tailscaled.state")) {
		t.Error("complete backup rejected")
	}
	if backupComplete(archive("etc/config/wireless")) || backupComplete([]byte("garbage")) || backupComplete(nil) {
		t.Error("incomplete backup accepted")
	}
}

func TestFirmwareNames(t *testing.T) {
	f := firmware{Version: "25.12.6", Target: "mediatek/filogic", Profile: "glinet_gl-mt3000"}
	if got := f.imageName(); got != "openwrt-25.12.6-hm-fleet-mediatek-filogic-glinet_gl-mt3000-squashfs-sysupgrade.bin" {
		t.Error(got)
	}
	if f.board() != "glinet,gl-mt3000" || f.containerImage("sdk") != "ghcr.io/openwrt/sdk:mediatek-filogic-v25.12.6" {
		t.Error(f.board(), f.containerImage("sdk"))
	}
}

// What follows the router on the command line belongs to the remote command.
func TestRemoteCommandKeepsItsFlags(t *testing.T) {
	root := rootCommand()
	for _, name := range []string{"ssh", "jump"} {
		cmd, args, err := root.Find([]string{name, "9", "ls", "-la", "--color"})
		if err != nil || cmd.Name() != name {
			t.Fatal(err)
		}
		if err := cmd.ParseFlags(args); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := strings.Join(cmd.Flags().Args(), " "); got != "9 ls -la --color" {
			t.Errorf("%s got %q", name, got)
		}
	}
}
