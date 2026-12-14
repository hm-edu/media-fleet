#!/bin/bash
# Runs inside the official OpenWrt SDK container. Called by "fleet build".
#   $WORK/relayd  the package directory (Makefile, patches/, files/)
#   $WORK/out     receives relayd.apk
# Builds relayd from upstream source plus our patches, for exactly the
# release and architecture of this SDK.
set -euo pipefail
: "${WORK:?}"

cd /builder
[ -f Makefile ] || ./setup.sh

# libubox (and what it needs) comes from the release's own package feed, so
# the binary links against the same library version the image ships.
./scripts/feeds update base
./scripts/feeds install libubox

# Our directory replaces the feed's relayd: same name, but under package/.
rm -rf package/relayd package/feeds/*/relayd
cp -R "$WORK/relayd" package/relayd
ls package/relayd/patches/*.patch >/dev/null || { echo "no patches in relayd/patches" >&2; exit 1; }

fail() { echo "RELAYD CHECK FAILED: $*" >&2; exit 1; }

make defconfig

# Unpack and patch first, and look at the result: every patch has to come off
# cleanly again, otherwise it is not in the source that gets compiled. (The
# SDK deletes the build directory after compiling, so this cannot wait.)
make package/relayd/prepare || make package/relayd/prepare V=s
src="$(find build_dir -maxdepth 2 -type d -name 'relayd-*' | head -n1)"
[ -n "$src" ] && [ -f "$src/main.c" ] || fail "unpacked source not found"
for p in package/relayd/patches/*.patch; do
	patch -R --dry-run -f -s -p1 -d "$src" < "$p" >/dev/null || fail "$(basename "$p") is not in the source"
done

make package/relayd/compile -j"$(nproc)" || make package/relayd/compile V=s

apk="$(find bin -name 'relayd-*.apk' | head -n1)"
[ -n "$apk" ] || fail "no package produced"
mkdir -p "$WORK/out"
cp -f "$apk" "$WORK/out/relayd.apk"
echo "RELAYD BUILD OK: $(basename "$apk")"
