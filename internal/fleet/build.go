package fleet

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type buildOpts struct {
	relayd    bool   // compile relayd even if its package is up to date
	reproduce bool   // compile relayd and require the result to equal the package in the tree
	out       string // where the image goes
}

// containerTool finds docker or podman. configured is the site's "docker"
// setting, if there is a site.
func containerTool(configured string) (string, error) {
	tool := configured
	if tool == "" {
		tool = os.Getenv("FLEET_DOCKER")
	}
	if tool == "" {
		for _, name := range []string{"docker", "podman"} {
			if _, err := exec.LookPath(name); err == nil {
				tool = name
				break
			}
		}
	}
	if tool == "" {
		return "", errors.New("docker (or podman) not found. Linux: Docker Engine or podman. macOS: OrbStack or Docker Desktop")
	}
	if _, err := exec.LookPath(tool); err != nil {
		return "", fmt.Errorf("%s not found", tool)
	}
	if _, err := run(nil, tool, "info"); err != nil {
		return "", fmt.Errorf("cannot talk to the %s daemon. macOS: start OrbStack or Docker Desktop. "+
			"Linux: is the service running and are you in the 'docker' group?", filepath.Base(tool))
	}
	return tool, nil
}

// inContainer runs build.sh from the input tree in an OpenWrt container and
// unpacks what it leaves in $WORK/out into outDir. Input and results travel
// as tar streams instead of bind mounts, so it behaves the same with
// OrbStack or Docker Desktop on macOS and with Docker or podman on Linux,
// whatever the user id, rootless mode or SELinux policy. The build's own
// output goes to log.
func inContainer(tool, image string, input tree, outDir string, log io.Writer, env ...string) error {
	// the OpenWrt build containers exist for x86-64 only
	args := []string{"run", "--rm", "-i", "--platform", "linux/amd64"}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	args = append(args, image, "bash", "-c", `
		set -e
		rm -rf /tmp/work && mkdir -p /tmp/work/out && tar -C /tmp/work -xf -
		WORK=/tmp/work bash /tmp/work/build.sh >&2
		tar -C /tmp/work/out -cf - .`)
	results, err := os.CreateTemp("", "fleet-build-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(results.Name())
	defer results.Close()

	cmd := exec.Command(tool, args...)
	cmd.Stdin = bytes.NewReader(input.tar())
	cmd.Stdout = results
	cmd.Stderr = log
	if err := cmd.Run(); err != nil {
		return err
	}
	if _, err := results.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return untar(results, outDir)
}

var makefileWarning = regexp.MustCompile(`^WARNING: Makefile`)

// buildRelayd compiles the relayd package source in the OpenWrt SDK
// container of the release and puts the package into the source tree
// (image/relayd/), from where it is compiled into fleet. With verify, the
// result has to equal the package that is already there.
func buildRelayd(tool, logPath string, verify bool) error {
	if _, err := os.Stat(filepath.FromSlash("relayd/Makefile")); err != nil {
		return errors.New("compiling relayd writes its package into the source tree: run this in the directory with go.mod")
	}
	pkg := filepath.FromSlash(relaydPackageName())
	old, oldErr := os.ReadFile(pkg)
	if verify && oldErr != nil {
		return fmt.Errorf("nothing to compare with: %s is missing", pkg)
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return err
	}
	logFile, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer logFile.Close()
	out, err := os.MkdirTemp("", "fleet-relayd-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out)

	var in tree
	in.addAssets("relayd", "relayd")
	in.add("build.sh", 0o755, asset("image/relayd-build.sh"))
	say("relayd: compiling for OpenWrt %s (takes about five minutes, log: %s)", fw.Version, rel(logPath))
	if err := inContainer(tool, fw.containerImage("sdk"), in, out, logFile); err != nil {
		logFile.Close()
		data, _ := os.ReadFile(logPath)
		var lines []string
		for _, l := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if !makefileWarning.MatchString(l) {
				lines = append(lines, l)
			}
		}
		if len(lines) > 40 {
			lines = lines[len(lines)-40:]
		}
		fmt.Fprintln(os.Stderr, strings.Join(lines, "\n"))
		return errors.New("relayd build failed")
	}

	raw, err := os.ReadFile(filepath.Join(out, "relayd.apk"))
	if err != nil {
		return fmt.Errorf("the build left no package: %v", err)
	}
	built, err := unpackRelayd(raw)
	if err != nil {
		return fmt.Errorf("built package cannot be unpacked: %v", err)
	}
	if !bytes.Equal(built.init, asset("relayd/files/relay.init")) {
		return errors.New("built package does not carry relayd/files/relay.init")
	}
	say("relayd: binary sha256 %s", built.binarySHA())
	if oldErr == nil {
		prev, err := unpackRelayd(old)
		if err == nil && prev.binarySHA() == built.binarySHA() && bytes.Equal(prev.init, built.init) {
			// same binary and init script; only the package wrapper (signature,
			// timestamps) would differ. Keep the file that is under version control.
			say("relayd: identical to %s - reproducible, package kept as it is", pkg)
			return nil
		}
		if verify {
			return fmt.Errorf("relayd: the binary compiled from relayd/ DIFFERS from the one in %s", pkg)
		}
		say("relayd: binary DIFFERS from the previous build - replacing the package")
	}
	if err := os.MkdirAll(filepath.Dir(pkg), 0o755); err != nil {
		return err
	}
	// one package per release: drop those built from earlier versions of the source
	stale, _ := filepath.Glob(filepath.Join(filepath.Dir(pkg), "relayd-"+fw.Version+"-*.apk"))
	for _, f := range stale {
		os.Remove(f)
	}
	if err := os.WriteFile(pkg, raw, 0o644); err != nil {
		return err
	}
	say("relayd: built %s", pkg)
	return nil
}

// imageInput is what the ImageBuilder container gets: the overlay for the
// root filesystem - first-boot script, the kit, and the patched relayd in
// place of the official package's files - and the recipe.
func imageInput(k kit) tree {
	var in tree
	in.addAssets("image/files", "files")
	for _, f := range k.files {
		in.add("files/usr/share/hm-fleet/"+f.name, f.mode, f.data)
	}
	in.add("files/usr/sbin/relayd", 0o755, k.relayd.binary)
	in.add("files/etc/init.d/relayd", 0o755, k.relayd.init)
	in.add("build.sh", 0o755, asset("image/container-build.sh"))
	return in
}

// cmdBuild works with or without a site: the image holds nothing of one.
func cmdBuild(siteFlag string, o buildOpts) error {
	configured := ""
	if o.out == "" {
		o.out = "dist"
	}
	if a, err := newApp(siteFlag); err == nil {
		configured = a.cfg.Docker
		if o.out == "dist" {
			o.out = a.path(imageDir)
		}
	} else if siteFlag != "" {
		return err
	}
	tool, err := containerTool(configured)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}

	_, _, pkgErr := relaydPackage()
	switch {
	case o.relayd || o.reproduce || pkgErr != nil:
		if err := buildRelayd(tool, filepath.Join(o.out, "relayd-build.log"), o.reproduce); err != nil {
			return err
		}
	default:
		say("relayd: %s matches the package source, not rebuilt", relaydPackageName())
	}
	k, err := genericKit()
	if err != nil {
		return err
	}

	err = inContainer(tool, fw.containerImage("imagebuilder"), imageInput(k), o.out, os.Stderr,
		"PROFILE="+fw.Profile, "PACKAGES="+strings.Join(fw.Packages, " "),
		"RELAYD_SHA="+k.relayd.binarySHA(), "RELAYD_INIT_SHA="+sha256Hex(k.relayd.init))
	if err != nil {
		return errors.New("image build failed")
	}
	img := filepath.Join(o.out, fw.imageName())
	sum, err := fileSHA256(img)
	if err != nil {
		return fmt.Errorf("the build left no %s", fw.imageName())
	}
	say("")
	say("image: %s", rel(img))
	say("sha256: %s", sum)
	return nil
}
