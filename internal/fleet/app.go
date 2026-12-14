// Package fleet is the fleet program: inventory and health of the routers,
// the self-healing kit, the firmware image, upgrades and the provisioning
// of new routers. cmd/fleet starts it; see README.md.
package fleet

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/ssh"
)

// version is "dev" unless Main is told otherwise by a release build.
var version = "dev"

// exitError ends the program with a status and prints nothing more: the
// command has already said what went wrong.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

var errReported = exitError{1}

// dialer makes a new SSH connection to one particular machine.
type dialer = func() (*ssh.Client, error)

type app struct {
	cfg   config
	site  string // directory with fleet.yaml, authorized_keys, ...
	tsBin string // tailscale client program

	stateMu  sync.Mutex // guards routers.tsv
	jumpOnce sync.Once
	jumpAddr string

	jumpMu sync.Mutex // guards jump
	jump   *ssh.Client

	keyOnce   sync.Once
	keySigner ssh.Signer
	keyErr    error
}

func newApp(siteFlag string) (*app, error) {
	site, err := findSite(siteFlag)
	if err != nil {
		return nil, err
	}
	cfg, err := loadConfig(site)
	if err != nil {
		return nil, err
	}
	return &app{cfg: cfg, site: site, tsBin: tailscaleBinary()}, nil
}

// run starts a local program and returns what it printed.
func run(stdin io.Reader, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Stdin = stdin
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func tailscaleBinary() string {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p
	}
	// not always on the PATH: the macOS app, a fresh Windows install
	for _, p := range []string{
		"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
		filepath.Join(os.Getenv("ProgramFiles"), "Tailscale", "tailscale.exe"),
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "tailscale"
}

// routerName turns "5" into "<prefix>5" and leaves full names alone.
func (a *app) routerName(s string) string {
	if strings.HasPrefix(s, a.cfg.Prefix) {
		return s
	}
	return a.cfg.Prefix + s
}

func versionString() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && len(s.Value) >= 12 {
				return "dev-" + s.Value[:12]
			}
		}
	}
	return version
}

const routersHelp = `Routers are given as numbers, full names or "all":  3 5 7 | router-3 | all`

func rootCommand() *cobra.Command {
	var site string
	// with loads the site before a command that needs one
	with := func(f func(a *app, args []string) error) func(*cobra.Command, []string) error {
		return func(_ *cobra.Command, args []string) error {
			a, err := newApp(site)
			if err != nil {
				return err
			}
			return f(a, args)
		}
	}

	root := &cobra.Command{
		Use:   "fleet",
		Short: "Keep a fleet of OpenWrt relay routers upgraded and reachable",
		Long: `fleet keeps a fleet of OpenWrt relay routers upgraded and reachable.

Started without a command in a terminal (or by a double click) it shows a
menu. Everything about one fleet - its name, jump host, trusted SSH keys -
lives in a site directory: --site, $FLEET_SITE, the current directory if it
has a fleet.yaml, ./site, or next to the program.`,
		Version:       versionString(),
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !interactive() {
				return cmd.Help()
			}
			return menu(site)
		},
	}
	root.PersistentFlags().StringVarP(&site, "site", "C", "", "site directory (default: see above)")
	root.CompletionOptions.HiddenDefaultCmd = true
	root.SetVersionTemplate("fleet {{.Version}}\n")

	initCmd := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create a site directory (settings, keys) to fill in; default: ./site",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dir := "site"
			if site != "" {
				dir = site
			}
			if len(args) == 1 {
				dir = args[0]
			}
			return cmdInit(dir)
		},
	}

	doctor := &cobra.Command{
		Use:   "doctor",
		Short: "Check this machine and your access: site, tailnet, key, firmware",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return cmdDoctor(site) },
	}

	var createKey bool
	key := &cobra.Command{
		Use:   "key",
		Short: "Show your public SSH key (the line the routers have to trust)",
		Args:  cobra.NoArgs,
		RunE:  with(func(a *app, _ []string) error { return a.cmdKey(createKey) }),
	}
	key.Flags().BoolVar(&createKey, "create", false, "create the key without asking if there is none")

	list := &cobra.Command{
		Use:   "list",
		Short: "Routers on the tailnet and their last known uplink address",
		Args:  cobra.NoArgs,
		RunE:  with(func(a *app, _ []string) error { return a.cmdList() }),
	}

	status := &cobra.Command{
		Use:   "status [routers]",
		Short: "Release, tailscale, clock, relayd, kit and fallback path of each router",
		Long:  "Health of the routers (default: all).\n\n" + routersHelp,
		RunE:  with(func(a *app, args []string) error { return a.cmdStatus(args) }),
	}

	harden := &cobra.Command{
		Use:   "harden <routers>",
		Short: "Install or refresh the self-healing kit, settings and keys (no reboot, no flash)",
		Long: "Brings the kit, the router settings from fleet.yaml and the trusted keys from\n" +
			"authorized_keys to the routers. Nothing is flashed or rebooted.\n\n" + routersHelp,
		Args: cobra.MinimumNArgs(1),
		RunE: with(func(a *app, args []string) error { return a.cmdHarden(args) }),
	}

	var bo buildOpts
	build := &cobra.Command{
		Use:   "build",
		Short: "Build the firmware image yourself (needs docker or podman)",
		Long: `Builds the firmware image in the official OpenWrt ImageBuilder container:
OpenWrt as described in image/firmware.yaml, the patched relayd and the kit.
The image holds nothing of a site; settings and keys reach a router with
"harden" or "provision" and survive every upgrade.

A released fleet downloads the image published with it and has no need for
this command. A fleet built from the source tree flashes what this command
left in the site's image directory.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error { return cmdBuild(site, bo) },
	}
	build.Flags().BoolVar(&bo.relayd, "relayd", false, "compile relayd again even if its package is up to date")
	build.Flags().BoolVar(&bo.reproduce, "reproduce", false, "compile relayd and fail unless it equals the package in the source tree")
	build.Flags().StringVar(&bo.out, "out", "", "directory for the image (default: <site>/image, without a site ./dist)")

	var checkOnly bool
	upgrade := &cobra.Command{
		Use:   "upgrade <routers>",
		Short: "Flash the routers one after the other; stops at the first problem",
		Long: "Flashes the firmware image, one router at a time, and verifies each before the\n" +
			"next. A router is only flashed if there is a second way in (jump host, your key)\n" +
			"and a complete backup of its configuration.\n\n" + routersHelp,
		Args: cobra.MinimumNArgs(1),
		RunE: with(func(a *app, args []string) error { return a.cmdUpgrade(args, checkOnly) }),
	}
	upgrade.Flags().BoolVar(&checkOnly, "check", false, "do every step up to the flash, then stop")

	var now bool
	packages := &cobra.Command{
		Use:   "packages [routers]",
		Short: "Weekly package self-upgrade: schedule, last run, what is waiting",
		Long: "The routers upgrade the packages named in fleet.yaml (router.auto_upgrade_packages)\n" +
			"by themselves, once a week, each on its own night. This shows where they stand.\n\n" + routersHelp,
		RunE: with(func(a *app, args []string) error { return a.cmdPackages(args, now) }),
	}
	packages.Flags().BoolVar(&now, "now", false, "run the upgrade now, one router after the other")

	sshCmd := &cobra.Command{
		Use:   "ssh <router> [command]",
		Short: "Shell or command on a router via Tailscale SSH",
		Args:  cobra.MinimumNArgs(1),
		RunE:  with(func(a *app, args []string) error { return a.cmdSSH(args) }),
	}
	sshCmd.Flags().SetInterspersed(false) // what follows the router belongs to the remote command

	jump := &cobra.Command{
		Use:   "jump <router|ip> [command]",
		Short: "Same, on the fallback path: via the jump host, with your own key",
		Args:  cobra.MinimumNArgs(1),
		RunE:  with(func(a *app, args []string) error { return a.cmdJump(args) }),
	}
	jump.Flags().SetInterspersed(false)

	adopt := &cobra.Command{
		Use:   "adopt <uplink-ip>",
		Short: "First contact with a router that fell off the tailnet (asks its root password once)",
		Args:  cobra.ExactArgs(1),
		RunE:  with(func(a *app, args []string) error { return a.cmdAdopt(args) }),
	}

	var po provisionOpts
	provision := &cobra.Command{
		Use:   "provision <number>",
		Short: "Set up a freshly flashed router cabled to this machine",
		Long: `Turns a router that is reachable on its LAN port into a verified member of
the fleet: name, uplink Wi-Fi with a fixed MAC address, clock, Tailscale,
relay mode. Connect this machine to a LAN port of the router first.

What is not given as a file is asked for.`,
		Args: cobra.ExactArgs(1),
	}
	provision.RunE = with(func(a *app, args []string) error {
		if !provision.Flags().Changed("tags") {
			po.tags = a.cfg.Provision.Tags
		}
		return a.cmdProvision(args[0], po)
	})
	pf := provision.Flags()
	pf.StringVar(&po.mac, "mac", "", "station MAC for the uplink (default: the router's own 5 GHz MAC)")
	pf.StringVar(&po.pskFile, "psk-file", "", "file with the Wi-Fi key for that MAC (default: ask)")
	pf.StringVar(&po.passwordFile, "password-file", "", "file with the root password to set (default: ask if none is set)")
	pf.StringVar(&po.authkeyFile, "authkey-file", "", "file with a Tailscale auth key (default: show a login link)")
	pf.StringVar(&po.tags, "tags", "", "Tailscale tags to request (default: provision.tailscale_tags)")
	pf.StringVar(&po.host, "host", "192.168.1.1", "LAN address of the router")
	pf.BoolVar(&po.flash, "flash", false, "flash the fleet image first if the router runs something else")
	pf.BoolVar(&po.force, "force", false, "go on although the name already exists on the tailnet")

	menuCmd := &cobra.Command{
		Use:   "menu",
		Short: "Show the menu (what fleet does when started without a command)",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return menu(site) },
	}

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Version of this program and the firmware it flashes",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			say("fleet %s", versionString())
			say("firmware: OpenWrt %s for %s (%s)", fw.Version, fw.Profile, fw.Target)
			if released() {
				say("image: %s", imageURL())
				say("sha256: %s", imageSHA256)
			} else {
				say("image: built locally (fleet build)")
			}
		},
	}

	root.AddCommand(menuCmd, doctor, key, list, status, harden, upgrade, packages, sshCmd, jump, adopt, provision,
		initCmd, build, versionCmd)
	return root
}

// pause keeps a window that was opened by a double click from vanishing
// with the message in it.
func pause() {
	if !interactive() {
		return
	}
	fmt.Print("\nPress Enter to close. ")
	bufio.NewReader(os.Stdin).ReadString('\n')
}

// Main runs the program and ends the process. A release build passes its
// version, the GitHub repository it was published in and the checksum of
// the firmware image published with it; a development build passes nothing.
func Main(releaseVersion, repo, imageSum string) {
	if releaseVersion != "" {
		version = releaseVersion
	}
	releaseRepo, imageSHA256 = repo, imageSum

	// cobra refuses to run when started from the Windows Explorer; a double
	// click is exactly how the menu is meant to be reached.
	cobra.MousetrapHelpText = ""
	enableColours()

	menuStart := len(os.Args) == 1
	err := rootCommand().Execute()
	if err == nil {
		return
	}
	code := 1
	var ee exitError
	if errors.As(err, &ee) {
		code = ee.code
	} else {
		fmt.Fprintln(os.Stderr, "fleet:", err)
	}
	if menuStart {
		pause()
	}
	os.Exit(code)
}
