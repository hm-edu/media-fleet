package fleet

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Known to a released fleet only (see Main): where its firmware image was
// published and what its checksum is. A development build has neither and
// uses the image of a local "fleet build".
var (
	releaseRepo = "" // owner/name on GitHub
	imageSHA256 = "" // of the sysupgrade image built for this release
)

// firmware is image/firmware.yaml: what gets built and flashed.
type firmware struct {
	Version  string // OpenWrt release
	Target   string // e.g. mediatek/filogic
	Profile  string // e.g. glinet_gl-mt3000
	Packages []string
}

var fw = loadFirmware()

var releasePattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-rc[0-9]+)?$`)

func loadFirmware() firmware {
	v := viper.New()
	v.SetConfigType("yaml")
	if err := v.ReadConfig(bytes.NewReader(asset("image/firmware.yaml"))); err != nil {
		panic(fmt.Sprintf("image/firmware.yaml: %v", err))
	}
	f := firmware{v.GetString("openwrt.version"), v.GetString("openwrt.target"), v.GetString("openwrt.profile"),
		v.GetStringSlice("packages")}
	if !releasePattern.MatchString(f.Version) || f.Target == "" || f.Profile == "" || len(f.Packages) == 0 {
		panic("image/firmware.yaml: openwrt.version (quoted, like \"25.12.6\"), target, profile and packages are required")
	}
	return f
}

// board is the name the device reports for the profile (glinet,gl-mt3000).
func (f firmware) board() string { return strings.Replace(f.Profile, "_", ",", 1) }

func (f firmware) imageName() string {
	return fmt.Sprintf("openwrt-%s-hm-fleet-%s-%s-squashfs-sysupgrade.bin",
		f.Version, strings.ReplaceAll(f.Target, "/", "-"), f.Profile)
}

func (f firmware) containerImage(kind string) string {
	return fmt.Sprintf("ghcr.io/openwrt/%s:%s-v%s", kind, strings.ReplaceAll(f.Target, "/", "-"), f.Version)
}

func released() bool { return releaseRepo != "" && imageSHA256 != "" && version != "dev" }

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// imageFile returns the firmware image to flash and its checksum. A released
// fleet takes exactly the image published with it, downloading it into the
// site's image directory on first use; a development build takes the image
// of a local "fleet build".
func (a *app) imageFile() (path, sum string, err error) {
	path = a.path(imageDir, fw.imageName())
	sum, err = fileSHA256(path)
	if !released() {
		if err != nil {
			return "", "", fmt.Errorf("no image for OpenWrt %s in %s - run: fleet build", fw.Version, rel(a.path(imageDir)))
		}
		return path, sum, nil
	}
	if err == nil && sum == imageSHA256 {
		return path, sum, nil
	}
	if err := a.downloadImage(path); err != nil {
		return "", "", err
	}
	return path, imageSHA256, nil
}

func imageURL() string {
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", releaseRepo, version, fw.imageName())
}

func (a *app) downloadImage(path string) error {
	url := imageURL()
	say("downloading the firmware image of fleet %s (OpenWrt %s) ...", version, fw.Version)
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("cannot download %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("cannot download %s: %s", url, resp.Status)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".download-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), resp.Body)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download of %s broke off: %v", url, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != imageSHA256 {
		return fmt.Errorf("%s does not have the checksum this fleet was built with (%s, expected %s) - not using it", url, got, imageSHA256)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	say("image: %s, sha256 matches", rel(path))
	return nil
}
