package fleet

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
)

// relaydFiles is what a relayd package installs.
type relaydFiles struct {
	binary []byte // /usr/sbin/relayd
	init   []byte // /etc/init.d/relayd
}

func (f relaydFiles) binarySHA() string { return sha256Hex(f.binary) }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// unpackRelayd reads a relayd .apk in the apk-tools v3 "ADB" format without
// needing apk. It refuses anything that is not exactly one ELF binary plus
// one rc.common init script starting relayd, so a different package can
// never end up in an image by accident.
func unpackRelayd(raw []byte) (relaydFiles, error) {
	blocks, err := adbDataBlocks(raw)
	if err != nil {
		return relaydFiles{}, err
	}
	var elf, init [][]byte
	for _, b := range blocks {
		switch {
		case bytes.HasPrefix(b, []byte("\x7fELF")):
			elf = append(elf, b)
		case bytes.HasPrefix(b, []byte("#!/bin/sh /etc/rc.common")):
			init = append(init, b)
		}
	}
	if len(elf) != 1 || len(init) != 1 {
		return relaydFiles{}, fmt.Errorf("expected 1 binary + 1 init script, found %d + %d", len(elf), len(init))
	}
	if !bytes.Contains(init[0], []byte("relayd")) {
		return relaydFiles{}, errors.New("init script does not start relayd - wrong package?")
	}
	return relaydFiles{binary: elf[0], init: init[0]}, nil
}

// adbDataBlocks returns the file contents stored in an ADB container.
func adbDataBlocks(raw []byte) ([][]byte, error) {
	if len(raw) < 8 {
		return nil, errors.New("not an apk v3 package (too short)")
	}
	adb := raw
	switch string(raw[:4]) {
	case "ADBd": // deflate-compressed container
		var err error
		if adb, err = io.ReadAll(flate.NewReader(bytes.NewReader(raw[4:]))); err != nil {
			return nil, fmt.Errorf("damaged apk package: %v", err)
		}
	case "ADB.":
	default:
		return nil, fmt.Errorf("not an apk v3 package (magic %q)", raw[:4])
	}
	if len(adb) < 8 || string(adb[4:8]) != "pckg" {
		return nil, errors.New("unexpected ADB schema")
	}
	var blocks [][]byte
	for off := uint64(8); off+4 <= uint64(len(adb)); {
		typeSize := binary.LittleEndian.Uint32(adb[off:])
		kind, size, hdr := typeSize>>30, uint64(typeSize&0x3FFFFFFF), uint64(4)
		if kind == 3 { // extended block header
			if off+16 > uint64(len(adb)) {
				break
			}
			kind, hdr = uint32(size), 16
			size = hdr + binary.LittleEndian.Uint64(adb[off+8:])
		}
		if size < hdr || off+size > uint64(len(adb)) {
			break
		}
		// data block: path index, file index, file content
		if kind == 2 && size >= hdr+8 {
			blocks = append(blocks, adb[off+hdr+8:off+size])
		}
		off += (size + 7) &^ 7
	}
	return blocks, nil
}
