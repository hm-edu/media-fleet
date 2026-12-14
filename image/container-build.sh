#!/bin/bash
# Runs inside the official OpenWrt ImageBuilder container. Called by "fleet build".
#   $WORK/files  overlay copied into the root filesystem
#   $WORK/out    results
set -euo pipefail
: "${WORK:?}" "${PROFILE:?}" "${PACKAGES:?}" "${RELAYD_SHA:?}" "${RELAYD_INIT_SHA:?}"

cd /builder
[ -f Makefile ] || ./setup.sh

# Work on a copy and set the modes that matter, whatever the host passed on.
rm -rf /tmp/files && cp -R "$WORK/files" /tmp/files
chmod 755 /tmp/files/usr/sbin/relayd /tmp/files/etc/init.d/relayd \
	/tmp/files/usr/share/hm-fleet/hm-fleet /tmp/files/etc/uci-defaults/99-hm-fleet

make image PROFILE="$PROFILE" PACKAGES="$PACKAGES" FILES=/tmp/files \
	BIN_DIR=/tmp/out EXTRA_IMAGE_NAME=hm-fleet

# ---- verify what actually ended up in the root filesystem ----
root="$(ls -d build_dir/target-*/root-* | head -n1)"
fail() { echo "IMAGE CHECK FAILED: $*" >&2; exit 1; }

[ "$(sha256sum < "$root/usr/sbin/relayd" | cut -c1-64)" = "$RELAYD_SHA" ] || fail "relayd binary is not the patched one"
[ "$(sha256sum < "$root/etc/init.d/relayd" | cut -c1-64)" = "$RELAYD_INIT_SHA" ] || fail "relayd init script is not the patched one"
ls "$root"/etc/rc.d/S??relayd >/dev/null 2>&1 || fail "relayd not enabled"
ls "$root"/etc/rc.d/S??tailscale >/dev/null 2>&1 || fail "tailscale not enabled"
[ -x "$root/usr/sbin/tailscaled" ] || fail "tailscaled missing"
[ -x "$root/usr/share/hm-fleet/hm-fleet" ] || fail "kit missing"
[ -x "$root/etc/uci-defaults/99-hm-fleet" ] || fail "first-boot script missing"
# the image is the same for every site: no keys, no settings
[ ! -e "$root/usr/share/hm-fleet/authorized_keys" ] && [ ! -e "$root/usr/share/hm-fleet/config" ] || fail "site files in the image"
[ -s "$root/usr/share/hm-fleet/relayd.apk" ] || fail "relayd package missing from the kit"
[ -e "$root/usr/libexec/sftp-server" ] || [ -e "$root/usr/lib/sftp-server" ] || fail "sftp-server missing"

{
	echo "relayd_rc=$(cd "$root/etc/rc.d" && ls S??relayd | tr '\n' ' ')"
	echo "tailscale_init_nologs=$(grep -c 'TS_NO_LOGS_NO_SUPPORT=true' "$root/etc/init.d/tailscale" || true)"
	echo "uci_defaults=$(ls "$root/etc/uci-defaults" | tr '\n' ' ')"
	echo "keep_d=$(ls "$root/lib/upgrade/keep.d" | tr '\n' ' ')"
} > /tmp/out/rootfs-check.txt
cp "$root/lib/wifi/mac80211.uc" /tmp/out/mac80211.uc 2>/dev/null || true
cp "$root/etc/init.d/tailscale" /tmp/out/tailscale.init 2>/dev/null || true

mkdir -p "$WORK/out" && cp -f /tmp/out/* "$WORK/out/"
echo "IMAGE CHECK OK"
