<h1 align="center">Media Fleet</h1>

<p align="center">
  <strong>Wi-Fi for media devices that only have Ethernet</strong><br>
  One program that keeps a fleet of OpenWrt relay routers upgraded and reachable.
</p>

<p align="center">
  <a href="https://github.com/hm-edu/media-fleet/actions/workflows/ci.yml"><img src="https://github.com/hm-edu/media-fleet/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/hm-edu/media-fleet/releases/latest"><img src="https://img.shields.io/github/v/release/hm-edu/media-fleet?label=release" alt="Latest release"></a>
  <a href="#license"><img src="https://img.shields.io/badge/license-GPL--3.0--or--later-blue" alt="License: GPL-3.0-or-later"></a>
</p>

<p align="center">
  <a href="#getting-started">Getting started</a> ·
  <a href="#everyday-use">Everyday use</a> ·
  <a href="#adding-a-new-router">Adding a router</a> ·
  <a href="ANLEITUNG.md">Deutsche Anleitung</a>
</p>

---

The routers bring screens, presentation and conferencing systems onto an existing Wi-Fi, each device with its own address there. `fleet` is the program that looks after them: one file for Windows, macOS and Linux, with a menu for everyday work and commands for everything else.

## Background

We run screens on mobile stands, together with wireless presentation and video-conferencing systems (Barco ClickShare, Poly). These devices only have an Ethernet port, and the stands end up in rooms and corners where no network outlet is in reach. So each stand carries a small router that joins the building's Wi-Fi as a client and hands that network on to its Ethernet ports.

![A media device is cabled to a router on the same stand; the router joins the existing network over Wi-Fi, and the device is reached directly at its own address](docs/overview.svg)

The routers do not put the devices behind an address of their own, as a travel router normally does with NAT. relayd passes DHCP and ARP between the Wi-Fi side and the Ethernet side, so every device gets its address from the existing network and is reachable there like any cabled device. That is the point of the whole setup: we can configure and upgrade a screen or a conferencing system from our desks, wherever its stand is at the moment.

A plain bridge would do the same, but a Wi-Fi client can only be bridged if the access points support it (WDS, four-address mode), and a managed campus Wi-Fi does not.

That leaves a fleet of routers that are moved around, switched off with the stand, and never near a cable when something goes wrong. `fleet` is the tooling that keeps them on one firmware and one configuration, and that gets us back in when one of them has dropped out.

## What it is for

The setup in more detail:

- Each router is a Wi-Fi **client** of an existing network and uses relayd to bridge the devices on its Ethernet ports into that network. The network admits each router by its MAC address.
- The routers are managed over Tailscale SSH. They are found by name prefix on the tailnet, so there is no inventory to maintain.
- One machine on the tailnet (the jump host) also reaches the routers' uplink addresses. It is the second way in when a router has dropped off the tailnet.
- The routers have no battery-backed clock.

The firmware is built for the GL.iNet GL-MT3000 (`mediatek/filogic`); [image/firmware.yaml](image/firmware.yaml) names the OpenWrt release, the device and the packages.

## Getting started

1. Install [Tailscale](https://tailscale.com/download) and log in to the tailnet the routers are on. It is the only thing `fleet` needs.
2. Download `fleet` for your system from the [releases page](https://github.com/hm-edu/media-fleet/releases). It is a single file.
3. Create a site directory and fill it in:

```sh
fleet init          # creates ./site with fleet.yaml and authorized_keys
fleet key           # shows your public SSH key, creates one if you have none
fleet doctor        # checks this machine and your access, changes nothing
```

`doctor` says what to do about every line that fails.

## Everyday use

Started without a command, by a double click or in a terminal, `fleet` shows a menu. The same things as commands:

```sh
fleet status                # release, tailscale, clock, relayd, kit, fallback path
fleet upgrade --check 5     # every step of an upgrade up to the flash, then stop
fleet upgrade 5             # flash one router, verify it, stop on any problem
fleet upgrade all           # the same, one router after the other
fleet harden all            # bring kit, settings and keys to the routers: no flash, no reboot
fleet packages              # weekly package self-upgrade: schedule, last run, what is waiting
fleet ssh 5                 # shell via Tailscale SSH
fleet jump 5                # shell via the jump host, with your own key
fleet provision 15          # set up a new router cabled to your machine
```

Routers are given as numbers (`5` is `<prefix>5`), full names or `all`.

## The site directory

Everything about one fleet is in its site directory. Nothing of it is in this repository or in the firmware image, so keep it in a private repository of its own.

```
site/fleet.yaml           settings: name prefix, jump host, uplink Wi-Fi, what the routers are told
site/authorized_keys      the public SSH keys the routers trust
site/fleet.local.yaml     your own overrides, e.g. ssh_key (optional, not shared)
site/routers.tsv          last known uplink address and MAC of each router (written by fleet)
site/image/               the firmware image: downloaded, or built locally
site/backups/             config backups taken before each flash - SECRET: Wi-Fi and Tailscale keys
site/logs/
```

`fleet` looks for it in `--site`, `$FLEET_SITE`, the current directory, `./site`, and next to the program. [site.example/fleet.yaml](site.example/fleet.yaml) explains every setting; each can also come from the environment (`FLEET_SSH_KEY`, `FLEET_JUMP_HOST`, …).

Three things are per person:

1. **Tailnet access.** Your account must be allowed Tailscale SSH to the routers and to the jump host.
2. **Your key.** `fleet key` shows your public key. Its line goes into `site/authorized_keys`; someone who already has access then runs `fleet harden all`, and from then on every router accepts it on the fallback path. The private key never leaves your machine.
3. **Another key file.** If your key is not `~/.ssh/id_ed25519`, put `ssh_key: ~/.ssh/<name>` into `site/fleet.local.yaml`. A key with a passphrase is taken from ssh-agent, or the passphrase is asked for.

### Handing it to colleagues on Windows

A folder with `fleet.exe` and the site directory next to it is all a colleague needs besides Tailscale: a double click opens the menu. `make handout` builds that folder as `dist/fleet-windows.zip`, with a German quick start. It copies the settings, the trusted keys and the router list, and never the config backups.

Windows warns about a program it does not know when it is started for the first time ("More info", then "Run anyway").

## Getting in when Tailscale is down

The jump host reaches dropbear on every router. The routers trust the keys in `site/authorized_keys`, not a key stored on the jump host; your own key is used through it and never leaves your machine.

```sh
fleet jump 5                # by name: uses the last known uplink address
fleet jump 192.0.2.17       # or by address
```

`fleet` remembers each router's uplink address and Wi-Fi MAC in `site/routers.tsv` and, if the DHCP address has changed, asks the jump host which addresses that MAC currently holds. relayd answers ARP for the devices behind it, so one router MAC holds several addresses there; `fleet` picks the one that is the router.

A router that has dropped off the tailnet but is still alive on the network can be repaired this way. If it does not have your key yet:

```sh
fleet adopt 192.0.2.17      # asks for that router's root password once, installs the kit and your key
```

## Adding a new router

1. Cable your machine to one of the router's LAN ports. It gets an address from the router by DHCP; if your wired interface is not set to DHCP, give it `192.168.1.2/24`.
2. Run:

```sh
fleet provision 15 --flash
```

The router has to run OpenWrt already, with or without the fleet image; `--flash` puts the fleet image on it if it runs something else. A router on the manufacturer's firmware gets the image through its web interface first (local upgrade, "keep settings" off).

The command then:

- shows the router's 5 GHz MAC and waits for the Wi-Fi key, so the address can be registered with the network at that point. Use `--mac` for a different address;
- sets the root password, the hostname, and the uplink with that MAC written into the config;
- waits for the uplink and a correct clock, then joins the tailnet with Tailscale SSH. Without `--authkey-file` it shows a login link;
- checks that the router answers over Tailscale, and only then removes the LAN address, switches to relay mode and reboots;
- runs the same checks as after an upgrade, including the fallback login via the jump host.

If it stops before the last step, the router still answers on `192.168.1.1`: fix the cause and run the same command again. Keys and passwords are asked for or read from files (`--psk-file`, `--password-file`, `--authkey-file`), never given on the command line.

The name must be free on the tailnet; an old, offline machine of the same name has to be removed in the admin console first. The requested tags (`provision.tailscale_tags`) must be allowed for whoever authenticates the router: you, or the auth key.

## What goes wrong on such routers, and what fixes it

| Problem | Cause | Fix |
|---|---|---|
| Tailscale gone after upgrading to 25.12 | The 25.12 package starts tailscaled with `TS_NO_LOGS_NO_SUPPORT=true`. A tailnet that requires logging rejects such nodes. Hand edits to the init script are lost on the next sysupgrade. | The kit rewrites the flag on first boot, at every boot and every 5 minutes. |
| Tailscale version jumping around | Tailscale's self-updater wrote static binaries over the packaged ones; sysupgrade reverted them. | Tailscale comes from the image. A leftover auto-update setting is cleared. |
| Clock wrong, NTP "sometimes broken" | ntpd runs in a sandbox with a copy of `/etc/resolv.conf` taken when it starts. If the Wi-Fi uplink is not up yet the copy is empty, so server names never resolve until ntpd is restarted. | Name time servers by address (`router.ntp_servers`). The kit measures the clock against NTP when the uplink comes up and every 5 minutes, restarts ntpd if it is off, and sets the clock directly if that does not help. |
| relayd patch lost on upgrade | It was installed by hand. | relayd is compiled from `relayd/` for the release and built into the image. The package is also kept on the router and re-installed if a foreign image replaces it. |
| Locked out when Tailscale fails | dropbear had no keys. | Your key is installed; the jump host is the way in. Every upgrade first proves this path works. |
| Wi-Fi on the world regulatory domain | No country was set on the radios. | `router.wifi_country`; the kit sets it on every router. |
| IPv6 different on every router | The relay sections were set by hand, each time a little differently. | `router.lan_ipv6`; the kit brings every router to the same layout. |
| Uplink lost after upgrade | The network knows each router by MAC; the 23.05 → 24.10 kernel also renamed the radio. | The station MAC is pinned in the config before flashing and the radio path is migrated. |

## How an upgrade runs

`fleet upgrade` handles one router at a time and stops at the first failed step, so a problem never reaches a second router. Per router:

1. Install the current kit, settings and keys.
2. Prove the fallback login via the jump host works. No way back in, no flash.
3. Check the station MAC is pinned and Tailscale is healthy.
4. Download a config backup to `site/backups/`.
5. Upload the image, compare checksums, let the router validate it (`sysupgrade -T`).
6. Flash, keeping the configuration.
7. Wait for the router on Tailscale; after 4 minutes also look for it via the jump host and, if it is only reachable there, print diagnostics.
8. Verify: release, Tailscale running and without health warnings, clock within 2 s, patched relayd running, same MAC, kit hooks present, fallback login, devices behind the router forwarded again.

`fleet upgrade --check` does steps 1 to 5 and stops. Devices behind a router are offline for about two to three minutes while it reboots.

## The image

The image is the same for every site: OpenWrt with the packages from [image/firmware.yaml](image/firmware.yaml), the patched relayd in place of the official package's files, and the kit under `/usr/share/hm-fleet/` with a first-boot script that installs it. It holds no keys and no settings. Those reach a router with `harden` or `provision`, live in `/etc/hm-fleet/` and survive every upgrade.

**Released.** Every release (see [Releases and dependencies](#releases-and-dependencies)) makes GitHub Actions build the image in OpenWrt's official ImageBuilder container and publish it together with the program. The image's checksum is compiled into that program: a released `fleet` downloads its image into `site/image/` on first use and flashes nothing else.

**Built yourself.** A `fleet` built from the source tree flashes the image of a local build:

```sh
make build && ./fleet build     # needs docker or podman
```

The build fails if the resulting root filesystem does not contain the patched relayd, the kit, or an enabled tailscale. The OpenWrt build containers exist for x86-64 only; OrbStack and Docker Desktop on a Mac bring their own emulation, an ARM Linux machine needs `qemu-user-static`.

To move to a new OpenWrt release, change `openwrt.version`, run `fleet build` (which also compiles relayd for it), commit the new relayd package, and upgrade one router first. Renovate opens the pull request for it when a release is out, and `fleet packages` says so as well.

## The patched relayd

`relayd/` is an ordinary OpenWrt package directory: the `Makefile` pins the upstream relayd commit, `patches/` holds the changes, `files/relay.init` is the init script with the GL-MT3000's interfaces.

| Patch | What it changes |
|---|---|
| `001-disable-packet-recv-type-filter` | relayd no longer restricts its per-interface packet socket to broadcast and multicast frames, so unicast frames reach it as well. |
| `002-fix-dhcp-reply-unicast-chaddr` | A forwarded DHCP reply is addressed to the client's hardware address from the DHCP header instead of being sent on unchanged. |

`fleet build` compiles it in OpenWrt's official SDK container and stores the package as `image/relayd/relayd-<release>-<hash>.apk`, where the hash covers everything in `relayd/`. That file is committed and compiled into `fleet`. The compile step (about five minutes) only runs when no package for the current release and sources exists; `fleet build --relayd` forces it. A package that does not match `relayd/` is never used, and the tests fail, so a changed patch cannot be rolled out with an old binary.

The build is reproducible, and the release workflow relies on it: `fleet build --reproduce` compiles relayd again and fails unless the binary is byte for byte the committed one. `fleet status` compares each router's binary with that checksum.

The package is tied to the OpenWrt release it was built for.

## The kit on the router

`/etc/hm-fleet/hm-fleet` is a single shell script, kept across every kind of sysupgrade via `/etc/sysupgrade.conf`. It is started from three places:

- `/etc/rc.local` at boot (re-creates the hooks an upgrade removed),
- `/etc/hotplug.d/iface/95-hm-fleet` when the uplink comes up,
- cron, every 5 minutes (and once a week for the package upgrade).

Because `rc.local`, the crontab and `/etc/hm-fleet/` all survive a sysupgrade, the fixes come back even after an upgrade with a foreign image (owut, LuCI attended sysupgrade). Everything it does is logged: `logread -e hm-fleet`. `hm-fleet status` prints the health summary `fleet status` is built from.

It does not log Tailscale back in, and it leaves a node alone that was stopped on purpose with `tailscale down`.

### Network settings

- `router.wifi_country`: the regulatory domain of the radios.
- `router.lan_ipv6: relay`: router advertisements, DHCPv6 and neighbour discovery are relayed between the uplink and both LAN ports, so the devices behind a router get IPv6 addresses from the uplink network, the way relayd gives them IPv4. The routers forward without filtering. `off` removes the relay; an empty value leaves each router as it is.

Applying either reloads the network over the link the router is managed through. The kit therefore does it in a background worker, never inside your SSH session: it backs up the config, applies the change, and waits up to three minutes for the uplink to answer again. If it does not, the backup is put back and the change is not tried again until the next `fleet harden`.

`fleet harden` says when a router is about to change; `fleet status` then shows `network-settings-pending` until it is done, or `NETWORK-SETTINGS-ROLLED-BACK`. On the router, `hm-fleet netconf-plan` lists what would be changed without changing anything.

### Package upgrades

**Automatic, on the router:** the packages named in `router.auto_upgrade_packages`. Each router upgrades them by itself once a week in the 03:00 hour, router N on weekday N mod 7, so a bad package reaches only a few routers a night. A run only starts when Tailscale is healthy, upgrades nothing but the listed packages, restarts Tailscale and waits for it to come back online. A run that leaves Tailscale unhealthy shows up as `package-upgrade-failed` in `fleet status`.

```sh
fleet packages            # schedule and last run per router, pending upgrades, new OpenWrt release?
fleet packages --now 1    # run the upgrade on router 1 immediately (via the jump host, verified afterwards)
```

There is no rollback: if a new package is bad, empty the list and `harden` the routers that have not upgraded yet. Affected ones stay reachable with `fleet jump`; flashing the fleet image brings back the version in the image.

**Not automatic, with a new image:** the base system, the kernel and relayd. Upgrading those package by package mixes two releases on one router. relayd in particular must never come from the feed, because the official package would replace the patched one.

## Development

```sh
make build      # ./fleet
make test       # gofmt, go vet, go test, shellcheck
make handout    # dist/fleet-windows.zip from ./site
```

`fleet` is built on cobra (commands), viper (settings), huh and lipgloss (menu, prompts, colour) and `golang.org/x/crypto/ssh`; it starts no `ssh` program. The Tailscale client and, for `build` only, docker or podman are the external programs it uses.

```
cmd/fleet/                the entry point
internal/fleet/           the program: commands, SSH, settings, image build
assets.go                 embeds the directories below into the program
kit/hm-fleet              the on-router script
provision/                the two scripts "provision" runs on a new router
relayd/                   relayd package source: Makefile, patches, init script
image/firmware.yaml       OpenWrt release, device, packages
image/*.sh, image/files/  recipes run in the SDK and ImageBuilder containers, first-boot script
image/relayd/*.apk        relayd compiled from relayd/, one per release
site.example/             what "fleet init" writes
handout/                  quick start that goes into the Windows hand-over
docs/                     the diagram in this README
renovate.json             dependency updates, including new OpenWrt releases
```

### Releases and dependencies

Releases need no hands. [auto-release.yml](.github/workflows/auto-release.yml) uses the shared hm-edu workflow: every Monday, and at once when a pull request labelled `security` is merged, it computes the next version from the commits since the last tag and pushes the tag. The tag starts [release.yml](.github/workflows/release.yml), which builds the firmware image and publishes it with the program. Nothing is released when nothing was committed.

Write commit subjects as [conventional commits](https://www.conventionalcommits.org), because they decide the version: `feat:` raises the minor version, a `!` or `BREAKING CHANGE` the major, everything else the patch level. The repository needs the organization secrets `RELEASE_APP_ID` and `RELEASE_APP_KEY`.

A release changes nothing on a router. Routers get a new image when someone runs `fleet upgrade` with that release.

[renovate.json](renovate.json) extends the shared `hm-edu/renovate-config:go` preset: Go modules and GitHub Actions are kept current and merged by themselves when CI is green, majors wait for a human. It also watches the OpenWrt release in `image/firmware.yaml`. That pull request is never merged by itself, and its tests stay red until the relayd package for the new release is committed.

## License

media-fleet is free software: you can redistribute it and modify it under the terms of the GNU General Public License, version 3 or (at your option) any later version. It comes without any warranty. See [LICENSE](LICENSE).

Copyright (C) 2026 the media-fleet authors.

Two things in it come from other projects and keep their own license:

- `relayd/` holds the OpenWrt package recipe for relayd and patches to relayd itself. Both are derived from works under the GNU General Public License, version 2 ([LICENSES/GPL-2.0-only.txt](LICENSES/GPL-2.0-only.txt)), and are under that license. The compiled package in `image/relayd/`, which `fleet` carries, is built from exactly that source: upstream relayd at the commit pinned in `relayd/Makefile`, plus the patches.
- The firmware image published with a release is OpenWrt: unmodified packages of the OpenWrt project under their own licenses, with sources at [git.openwrt.org](https://git.openwrt.org), plus that relayd and the kit from this repository.
