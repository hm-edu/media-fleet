// Package assets holds what the fleet program carries with it: the
// on-router kit, the recipes that run in the OpenWrt build containers, the
// relayd package source and its compiled package, the scripts "provision"
// runs on a new router, and the site template.
//
// It is the one Go file in the root of the source tree because files can
// only be embedded from the directory of a Go file or below. The program
// itself is in internal/fleet, its entry point in cmd/fleet.
package assets

import "embed"

// FS has the files under the paths they have in the source tree.
//
//go:embed kit/hm-fleet
//go:embed image/container-build.sh image/relayd-build.sh image/firmware.yaml image/files image/relayd
//go:embed relayd
//go:embed provision/uplink.sh provision/relay.sh
//go:embed site.example
var FS embed.FS
