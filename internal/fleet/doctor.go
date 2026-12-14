package fleet

import (
	"errors"
	"fmt"
	"io/fs"
	"runtime"
	"strings"
)

// cmdDoctor checks that this machine and this person have what the other
// commands need, and says what to do about each thing that is missing.
// It changes nothing.
func cmdDoctor(siteFlag string) error {
	failed := false
	// no reports a failed step, followed by what to do about it
	no := func(detail string, hints ...string) {
		bad(detail)
		failed = true
		for _, h := range hints {
			say("      %s", h)
		}
	}
	section := func(title string) {
		say("")
		say("%s", head.Render("== "+title))
	}

	say("%s", head.Render(fmt.Sprintf("== fleet %s on %s/%s", versionString(), runtime.GOOS, runtime.GOARCH)))
	step("site directory")
	site, err := findSite(siteFlag)
	if err != nil {
		no(err.Error())
		return errReported
	}
	ok(rel(site))
	step("settings (" + confFile + ")")
	cfg, err := loadConfig(site)
	if err != nil {
		no(err.Error())
		return errReported
	}
	ok("routers " + cfg.Prefix + "*, jump host " + cfg.Jump.Host)
	a := &app{cfg: cfg, site: site, tsBin: tailscaleBinary()}
	step("keys the routers trust")
	if keys, err := a.authorizedKeys(); err != nil {
		no(err.Error(), "One public key per line in "+rel(a.path(keysFile))+"; fleet key shows yours.")
	} else {
		ok(fmt.Sprintf("%d in %s", strings.Count(string(keys), "\n"), keysFile))
	}

	section("tailnet (everything but build)")
	step("tailscale")
	st, err := a.tailnet()
	running := err == nil && st.BackendState == "Running"
	switch {
	case err != nil:
		no("no answer from the Tailscale client", "Install Tailscale (tailscale.com/download) and log in to the tailnet the routers are on.")
	case !running:
		no(st.BackendState, "Log in to the tailnet the routers are on (Windows/macOS: the Tailscale icon; Linux: sudo tailscale up).")
	default:
		ok("logged in")
	}
	step("routers on the tailnet")
	peers, _ := a.peers()
	online := 0
	for _, p := range peers {
		if p.online {
			online++
		}
	}
	switch {
	case len(peers) > 0:
		ok(fmt.Sprintf("%d of %d online", online, len(peers)))
	case running:
		no("none named "+cfg.Prefix+"*", "Your tailnet account does not see them: ask for access to the routers.")
	default:
		no("unknown without Tailscale")
	}
	step("jump host " + cfg.Jump.Host)
	jumpWorks := false
	switch ip := a.jumpIP(); {
	case ip == "":
		no("not visible on the tailnet")
	default:
		if _, err := capture(a.jumpClientFresh, "true", nil); err != nil {
			no("no login as "+cfg.Jump.User+"@"+ip, "The fallback path, upgrades and provisioning go through it: ask for SSH access to "+cfg.Jump.Host+".")
		} else {
			ok(cfg.Jump.User + "@" + ip)
			jumpWorks = true
		}
	}

	section("your key (fallback path, upgrade, provision)")
	step("private key")
	line, err := publicKeyLine(cfg.SSHKey)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		no(cfg.SSHKey+" not found", "Create one with: fleet key",
			"Or point at the key you already use: ssh_key in "+rel(a.path(localConfFile))+".")
	case err != nil:
		no(err.Error())
	default:
		ok(cfg.SSHKey)
		step("listed in " + keysFile)
		if a.keyListed(line) {
			ok("")
		} else {
			no("no", "Send this line to whoever maintains the site; it reaches the routers with: fleet harden all", "", line, "")
		}
		step("a router accepts it via " + cfg.Jump.Host)
		accepted := ""
		known := a.readKnown()
		if len(known) > 3 {
			known = known[:3]
		}
		if jumpWorks {
			for _, k := range known {
				if _, err := a.jumpTo(k.name, "true"); err == nil {
					accepted = k.name
					break
				}
			}
		}
		switch {
		case accepted != "":
			ok(accepted)
		case !jumpWorks:
			no("cannot tell without the jump host")
		case len(known) == 0:
			say("no router known yet  (fleet status fills %s)", routersFile)
		default:
			no("no login on the first routers in "+routersFile, "Expected until your key has been rolled out with: fleet harden all")
		}
	}

	section("firmware (upgrade, provision --flash)")
	step("relayd package")
	if _, files, err := relaydPackage(); err != nil {
		no("missing for OpenWrt "+fw.Version, "In the source tree: fleet build")
	} else {
		ok("patched, sha256 " + files.binarySHA()[:12])
	}
	step("image for OpenWrt " + fw.Version)
	path := a.path(imageDir, fw.imageName())
	sum, err := fileSHA256(path)
	switch {
	case released() && err == nil && sum == imageSHA256:
		ok("downloaded, checksum matches")
	case released():
		say("is downloaded on first use  (%s)", imageURL())
	case err == nil:
		ok("built here, sha256 " + sum[:12])
	default:
		say("not built yet  (fleet build; this is a development build of fleet)")
	}
	if !released() {
		step("docker (build only)")
		if tool, err := containerTool(cfg.Docker); err != nil {
			say("not usable  (%v)", err)
		} else {
			ok(tool)
		}
	}

	say("")
	if failed {
		say("see the %s lines above.", fail.Render("FAILED"))
		return errReported
	}
	say("%s", good.Render("all good."))
	return nil
}
