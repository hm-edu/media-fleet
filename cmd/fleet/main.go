// fleet keeps a fleet of OpenWrt relay routers upgraded and reachable.
// See README.md.
package main

import "github.com/hm-edu/media-fleet/internal/fleet"

// Set by the release build:
//
//	-ldflags "-X main.version=v1.2.3 -X main.releaseRepo=owner/name -X main.imageSHA256=..."
var (
	version     = "" // the release tag
	releaseRepo = "" // GitHub repository the release was published in
	imageSHA256 = "" // of the firmware image published with the release
)

func main() { fleet.Main(version, releaseRepo, imageSHA256) }
