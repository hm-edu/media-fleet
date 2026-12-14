#!/bin/sh
# Part 2 of "fleet provision", run on the new router over Tailscale: drop
# the LAN, become a relay for the Ethernet ports, reboot.
# With TEST=<dir> only the configuration in <dir> is written (for tests).
# shellcheck disable=SC2154
main() {
	U() { uci ${TEST:+-c "$TEST"} "$@"; }

	U -q delete network.lan
	i=0
	while U -q get "network.@device[$i]" >/dev/null; do
		if [ "$(U -q get "network.@device[$i].name")" = br-lan ]; then
			U delete "network.@device[$i]"
		else
			i=$((i + 1))
		fi
	done
	for p in eth0 eth1; do
		U set "network.$p=interface"
		U set "network.$p.proto=none"
		U set "network.$p.device=$p"
	done

	U -q delete dhcp.lan
	U -q delete dhcp.wan
	for p in eth0 eth1 wan6; do
		U set "dhcp.$p=dhcp"
		U set "dhcp.$p.interface=$p"
		U set "dhcp.$p.ignore=1"
		U set "dhcp.$p.ra=relay"
		U set "dhcp.$p.dhcpv6=relay"
		U set "dhcp.$p.ndp=relay"
	done
	U set dhcp.wan6.master=1

	# as on the rest of the fleet: no zones, nothing filtered
	for t in zone forwarding rule redirect; do
		while U -q delete "firewall.@${t}[0]"; do :; done
	done
	U set firewall.@defaults[0].input=ACCEPT
	U set firewall.@defaults[0].output=ACCEPT
	U set firewall.@defaults[0].forward=ACCEPT

	U commit network
	U commit dhcp
	U commit firewall
	[ -n "${TEST:-}" ] && return 0
	echo "RESULT relay=configured"
	reboot
}
main </dev/null
