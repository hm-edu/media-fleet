#!/bin/sh
# Part 1 of "fleet provision", run on the new router over its LAN port:
# identity, uplink with a fixed MAC address, clock, Tailscale. The LAN
# address stays untouched, so a failed run can simply be repeated.
#
# fleet puts the values in front of this script:
#   NAME MAC SSID PSK PW AUTHKEY TAGS
# With TEST=<dir> only the configuration in <dir> is written (for tests).
# shellcheck disable=SC2154,SC3043
main() {
	fail() { echo "PROVISION-FAILED: $*"; exit 1; }
	U() { uci ${TEST:+-c "$TEST"} "$@"; }
	live() { [ -n "${TEST:-}" ] || "$@"; }
	sections() { U -q show wireless | sed -n "s/^wireless\.\([^.=]*\)=$1\$/\1/p"; }

	# keep relayd away from the laptop while the LAN bridge and its DHCP server exist
	live mkdir -p /tmp/hm-fleet
	live touch /tmp/hm-fleet/hold-relayd
	live /etc/init.d/relayd stop 2>/dev/null

	if [ -n "$PW" ] && [ -z "${TEST:-}" ]; then
		printf '%s\n%s\n' "$PW" "$PW" | passwd root >/dev/null 2>&1 || fail "could not set the root password"
		echo "root password set"
	fi

	U set system.@system[0].hostname="$NAME"
	U commit system
	live sh -c 'echo "$0" > /proc/sys/kernel/hostname' "$NAME"

	for s in $(sections wifi-iface); do U delete "wireless.$s"; done
	# regulatory domain from the kit's settings, set while the cable is the way in
	[ -n "${TEST:-}" ] || [ ! -f /etc/hm-fleet/config ] || . /etc/hm-fleet/config
	r5=""
	for r in $(sections wifi-device); do
		[ -z "${WIFI_COUNTRY:-}" ] || U set "wireless.$r.country=$WIFI_COUNTRY"
		if [ -z "$r5" ] && [ "$(U -q get "wireless.$r.band")" = 5g ]; then
			r5="$r"
			U -q delete "wireless.$r.disabled"
		else
			U set "wireless.$r.disabled=1"
		fi
	done
	[ -n "$r5" ] || fail "no 5 GHz radio in /etc/config/wireless"
	U set wireless.wifinet0=wifi-iface
	U set wireless.wifinet0.device="$r5"
	U set wireless.wifinet0.mode=sta
	U set wireless.wifinet0.ssid="$SSID"
	U set wireless.wifinet0.encryption=psk2
	U set wireless.wifinet0.key="$PSK"
	U set wireless.wifinet0.macaddr="$MAC"
	U set wireless.wifinet0.network='wan wan6'
	U set network.wan=interface
	U set network.wan.proto=dhcp
	U -q delete network.wan.device
	U set network.wan6=interface
	U set network.wan6.proto=dhcpv6
	U set network.wan6.reqaddress=try
	U set network.wan6.reqprefix=auto
	U set network.wan6.norelease=1
	U -q delete network.wan6.device
	# The stock firewall drops whatever arrives on tailscale0, which is in no
	# zone. Open the default policy now; the wan zone keeps its own rules.
	U set firewall.@defaults[0].input=ACCEPT
	U commit wireless
	U commit network
	U commit firewall
	[ -n "${TEST:-}" ] && return 0

	reload_config
	echo "waiting for the uplink ($SSID as $MAC) ..."
	i=0
	while [ $i -lt 45 ] && ! ip route | grep -q '^default .* dev phy'; do
		sleep 2
		i=$((i + 1))
	done
	ip route | grep -q '^default .* dev phy' || {
		logread | grep -iE 'wpa_supplicant|phy[0-9]-sta' | tail -n 8
		fail "no uplink. Is $MAC allowed on $SSID, and is the key the one that belongs to it?"
	}
	echo "uplink up: $(ip route | sed -n 's/^default .* src \([0-9.]*\).*/\1/p' | head -n1)"

	# tailscale needs a correct clock for TLS; the kit sets it without waiting for ntpd
	/etc/hm-fleet/hm-fleet check
	off="$(/etc/hm-fleet/hm-fleet status | sed -n 's/^ntp_offset=//p')"
	case "$off" in [-+]0.* | [-+]1.*) ;; *)
		sleep 15
		/etc/hm-fleet/hm-fleet check
		off="$(/etc/hm-fleet/hm-fleet status | sed -n 's/^ntp_offset=//p')" ;;
	esac
	echo "clock offset: ${off}s"

	if [ "$(tailscale status --json 2>/dev/null | jsonfilter -e '@.BackendState')" != Running ]; then
		set -- up --ssh --timeout 600s
		[ -n "$TAGS" ] && set -- "$@" --advertise-tags="$TAGS"
		if [ -n "$AUTHKEY" ]; then
			(umask 077; printf '%s' "$AUTHKEY" > /tmp/.tsk)
			set -- "$@" --auth-key=file:/tmp/.tsk
		else
			echo "open the link below to add this router to the tailnet:"
		fi
		tailscale "$@" 2>&1
		rc=$?
		rm -f /tmp/.tsk
		[ $rc -eq 0 ] || fail "tailscale up failed"
	fi
	js="$(tailscale status --json 2>/dev/null)"
	[ "$(echo "$js" | jsonfilter -e '@.BackendState')" = Running ] || fail "tailscale is not running"
	echo "RESULT tsip=$(tailscale ip -4 2>/dev/null | head -n1)"
	echo "RESULT tsname=$(echo "$js" | jsonfilter -e '@.Self.DNSName' | cut -d. -f1)"
	echo "RESULT uplink=$(ip route | sed -n 's/^default .* src \([0-9.]*\).*/\1/p' | head -n1)"
}
main </dev/null
