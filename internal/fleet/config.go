package fleet

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/viper"
)

// Files and directories of a site, relative to the site directory.
const (
	confFile      = "fleet.yaml"
	localConfFile = "fleet.local.yaml" // personal overrides, not shared
	keysFile      = "authorized_keys"
	routersFile   = "routers.tsv"
	imageDir      = "image"   // firmware image: downloaded, or built locally
	backupDir     = "backups" // config backups taken before a flash (secret)
	logDir        = "logs"
)

// config is a site's fleet.yaml.
type config struct {
	Prefix string `mapstructure:"prefix"` // routers are the tailnet machines whose name starts with this
	Jump   struct {
		Host string `mapstructure:"host"`
		User string `mapstructure:"user"`
	} `mapstructure:"jump"`
	SSHKey    string `mapstructure:"ssh_key"`
	Docker    string `mapstructure:"docker"`
	Provision struct {
		SSID string `mapstructure:"ssid"`
		Tags string `mapstructure:"tailscale_tags"`
	} `mapstructure:"provision"`
	Router routerConf `mapstructure:"router"`
}

// routerConf is what every router of the site is told; the kit reads it as
// /etc/hm-fleet/config.
type routerConf struct {
	NTPServers  []string `mapstructure:"ntp_servers"`
	NTPProbes   []string `mapstructure:"ntp_probes"`
	MaxOffset   int      `mapstructure:"max_clock_offset"`
	LogSize     int      `mapstructure:"log_size"`
	AutoUpgrade []string `mapstructure:"auto_upgrade_packages"`
	WifiCountry string   `mapstructure:"wifi_country"`
	LanIPv6     string   `mapstructure:"lan_ipv6"`
}

// findSite locates the site directory: the flag, $FLEET_SITE, the current
// directory, ./site, then next to the program (so a folder holding fleet.exe
// and the site works from anywhere, a double click included).
func findSite(flag string) (string, error) {
	has := func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, confFile))
		return err == nil
	}
	for _, c := range []struct{ dir, from string }{{flag, "--site"}, {os.Getenv("FLEET_SITE"), "$FLEET_SITE"}} {
		if c.dir == "" {
			continue
		}
		if !has(c.dir) {
			return "", fmt.Errorf("%s points at %s, which has no %s (create one with: fleet init %s)", c.from, c.dir, confFile, c.dir)
		}
		return filepath.Abs(c.dir)
	}
	candidates := []string{".", "site"}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Dir(exe), filepath.Join(filepath.Dir(exe), "site"))
	}
	for _, dir := range candidates {
		if has(dir) {
			return filepath.Abs(dir)
		}
	}
	return "", errors.New("no site directory found (looked for " + confFile + " here, in ./site and next to the program). " +
		"Create one with: fleet init   - or point --site or $FLEET_SITE at the one you have")
}

var (
	hostPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]*$`)
	userPattern    = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)
	prefixPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	packagePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._+-]*$`)
	countryPattern = regexp.MustCompile(`^([A-Z]{2})?$`)
	tagsPattern    = regexp.MustCompile(`^(tag:[A-Za-z0-9-]+(,tag:[A-Za-z0-9-]+)*)?$`)
)

func loadConfig(site string) (config, error) {
	v := viper.New()
	home, _ := os.UserHomeDir()
	v.SetDefault("jump.user", "root")
	v.SetDefault("ssh_key", filepath.Join(home, ".ssh", "id_ed25519"))
	v.SetDefault("docker", "")
	v.SetDefault("provision.ssid", "")
	v.SetDefault("provision.tailscale_tags", "")
	// the same values the kit falls back to on a router without a config
	v.SetDefault("router.ntp_servers", []string{"0.openwrt.pool.ntp.org", "1.openwrt.pool.ntp.org"})
	v.SetDefault("router.ntp_probes", []string{"0.openwrt.pool.ntp.org"})
	v.SetDefault("router.max_clock_offset", 2)
	v.SetDefault("router.log_size", 512)
	v.SetDefault("router.auto_upgrade_packages", []string{})
	v.SetDefault("router.wifi_country", "")
	v.SetDefault("router.lan_ipv6", "")
	// FLEET_SSH_KEY, FLEET_DOCKER, FLEET_JUMP_HOST, ...
	v.SetEnvPrefix("FLEET")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	file := filepath.Join(site, confFile)
	v.SetConfigFile(file)
	if err := v.ReadInConfig(); err != nil {
		return config{}, err
	}
	local := filepath.Join(site, localConfFile)
	if _, err := os.Stat(local); err == nil {
		v.SetConfigFile(local)
		if err := v.MergeInConfig(); err != nil {
			return config{}, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return config{}, err
	}

	var c config
	// exact: a misspelt setting is an error, not silently ignored
	if err := v.UnmarshalExact(&c); err != nil {
		return config{}, fmt.Errorf("%s: %v", file, err)
	}
	if strings.HasPrefix(c.SSHKey, "~/") {
		c.SSHKey = filepath.Join(home, c.SSHKey[2:])
	}
	c.SSHKey = os.ExpandEnv(c.SSHKey)
	if err := c.validate(); err != nil {
		return config{}, fmt.Errorf("%s: %v", file, err)
	}
	return c, nil
}

func (c config) validate() error {
	check := func(ok bool, format string, a ...any) error {
		if ok {
			return nil
		}
		return fmt.Errorf(format, a...)
	}
	r := c.Router
	lists := []struct {
		name    string
		values  []string
		pattern *regexp.Regexp
	}{
		{"router.ntp_servers", r.NTPServers, hostPattern},
		{"router.ntp_probes", r.NTPProbes, hostPattern},
		{"router.auto_upgrade_packages", r.AutoUpgrade, packagePattern},
	}
	errs := []error{
		check(prefixPattern.MatchString(c.Prefix), "prefix %q: expected the start of the routers' tailnet names, like \"router-\"", c.Prefix),
		check(hostPattern.MatchString(c.Jump.Host), "jump.host %q: expected the tailnet name of the jump host", c.Jump.Host),
		check(userPattern.MatchString(c.Jump.User), "jump.user %q is not a user name", c.Jump.User),
		check(tagsPattern.MatchString(c.Provision.Tags), "provision.tailscale_tags %q: expected tag:a or tag:a,tag:b", c.Provision.Tags),
		check(len(r.NTPServers) > 0 && len(r.NTPProbes) > 0, "router.ntp_servers and router.ntp_probes need at least one entry"),
		check(r.MaxOffset >= 1, "router.max_clock_offset must be at least 1 second"),
		check(r.LogSize >= 64, "router.log_size must be at least 64 KiB"),
		check(countryPattern.MatchString(r.WifiCountry), "router.wifi_country %q: expected two capital letters, like DE", r.WifiCountry),
		check(r.LanIPv6 == "" || r.LanIPv6 == "relay" || r.LanIPv6 == "off", "router.lan_ipv6 %q: expected relay, off or nothing", r.LanIPv6),
	}
	for _, l := range lists {
		for _, v := range l.values {
			errs = append(errs, check(l.pattern.MatchString(v), "%s: %q is not a valid entry", l.name, v))
		}
	}
	return errors.Join(errs...)
}

// shell renders the settings as the file the kit sources on the router.
// Every value has passed validate, so none contains a quote.
func (r routerConf) shell() []byte {
	var b bytes.Buffer
	b.WriteString("# Written by fleet from the site's fleet.yaml. Changes made here are\n# overwritten by the next \"fleet harden\".\n")
	for _, kv := range [][2]string{
		{"NTP_SERVERS", strings.Join(r.NTPServers, " ")},
		{"NTP_PROBES", strings.Join(r.NTPProbes, " ")},
		{"MAX_OFFSET", fmt.Sprint(r.MaxOffset)},
		{"LOG_SIZE", fmt.Sprint(r.LogSize)},
		{"AUTO_UPGRADE_PKGS", strings.Join(r.AutoUpgrade, " ")},
		{"WIFI_COUNTRY", r.WifiCountry},
		{"LAN_IPV6", r.LanIPv6},
	} {
		fmt.Fprintf(&b, "%s='%s'\n", kv[0], kv[1])
	}
	return b.Bytes()
}

func (a *app) path(elem ...string) string {
	return filepath.Join(append([]string{a.site}, elem...)...)
}

// rel shortens a path for display when it lies below the current directory.
func rel(path string) string {
	if wd, err := os.Getwd(); err == nil && filepath.Dir(wd) != wd {
		if r, err := filepath.Rel(wd, path); err == nil && !strings.HasPrefix(r, "..") {
			return r
		}
	}
	return path
}

// ---------------------------------------------------------- init ----

// cmdInit creates a site directory from the template in this program.
// Existing files are left alone.
func cmdInit(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for src, dst := range map[string]string{
		"site.example/fleet.yaml":      confFile,
		"site.example/authorized_keys": keysFile,
		"site.example/gitignore":       ".gitignore",
	} {
		target := filepath.Join(dir, dst)
		if _, err := os.Stat(target); err == nil {
			say("kept     %s", rel(target))
			continue
		}
		if err := os.WriteFile(target, asset(src), 0o644); err != nil {
			return err
		}
		say("created  %s", rel(target))
	}
	say("")
	say("Next: fill in %s, put your public key into %s (fleet key shows it),", rel(filepath.Join(dir, confFile)), rel(filepath.Join(dir, keysFile)))
	say("then run: fleet doctor")
	return nil
}
