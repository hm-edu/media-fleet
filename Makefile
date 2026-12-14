# For the maintainer of the source tree. Users need none of this: they get
# a released fleet, or the folder made by "make handout".

SITE ?= site
HANDOUT := dist/handout/fleet
# FLEET_EXE: a released fleet-windows-amd64.exe to hand out instead of one
# built from this tree (a released one downloads its image itself).
FLEET_EXE ?=

.PHONY: build test handout clean

build:
	go build -o fleet ./cmd/fleet

test:
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }
	go vet ./...
	go test ./...
	shellcheck -s dash -S warning -e SC3043 kit/hm-fleet provision/*.sh image/files/etc/uci-defaults/99-hm-fleet
	shellcheck -S warning image/*.sh

# One folder for a colleague on Windows: the program, the site's settings
# and trusted keys, and a quick start. Only the files named here are copied -
# never the config backups, which hold Wi-Fi and Tailscale keys.
handout:
	@test -f $(SITE)/fleet.yaml || { echo "no site in $(SITE) (make handout SITE=<dir>)"; exit 1; }
	rm -rf dist/handout dist/fleet-windows.zip
	mkdir -p $(HANDOUT)/site
ifeq ($(FLEET_EXE),)
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o $(HANDOUT)/fleet.exe ./cmd/fleet
	@ls $(SITE)/image/*-squashfs-sysupgrade.bin >/dev/null 2>&1 || { echo "no image in $(SITE)/image - run: ./fleet build"; exit 1; }
	mkdir -p $(HANDOUT)/site/image
	cp $(SITE)/image/*-squashfs-sysupgrade.bin $(HANDOUT)/site/image/
else
	cp $(FLEET_EXE) $(HANDOUT)/fleet.exe
endif
	cp $(SITE)/fleet.yaml $(SITE)/authorized_keys $(HANDOUT)/site/
	@if [ -f $(SITE)/routers.tsv ]; then cp $(SITE)/routers.tsv $(HANDOUT)/site/; fi
	sed 's/$$/\r/' handout/LIESMICH.txt > $(HANDOUT)/LIESMICH.txt
	cp ANLEITUNG.md LICENSE $(HANDOUT)/
	cd dist/handout && zip -qr ../fleet-windows.zip fleet
	@echo "dist/fleet-windows.zip"

clean:
	rm -rf dist fleet fleet.exe
