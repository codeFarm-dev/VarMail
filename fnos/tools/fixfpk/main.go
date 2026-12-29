// fixfpk 修正 fnpack 在 Windows 上打出的 fpk 包内权限位：
//   - 外层 cmd/* 脚本与目录 0755，其余 0644；
//   - 无签名包：同时重打内层 app.tgz（varmail 二进制与目录 0755）并刷新 manifest 的 checksum（MD5）；
//   - 签名包（含 META-INF/signature.json）：仅修正外层 tar 头权限，保持 app.tgz / manifest / META-INF/*
//     文件内容逐字节不变，避免破坏开发者签名（varmail 可执行位由 cmd/install_callback 与 cmd/upgrade_callback 补齐）。
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
)

type tarEntry struct {
	hdr  *tar.Header
	body []byte
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: fixfpk <in.fpk> <out.fpk>")
		os.Exit(2)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}

	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	tr := tar.NewReader(zr)

	var entries []tarEntry
	signed := false

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			panic(err)
		}

		// 外层：目录与 cmd/* 脚本 0755，其余 0644
		if hdr.Typeflag == tar.TypeDir {
			hdr.Mode = 0o755
		} else if hdr.Name == "cmd" || strings.HasPrefix(hdr.Name, "cmd/") {
			hdr.Mode = 0o755
		} else {
			hdr.Mode = 0o644
		}

		if hdr.Name == "META-INF/signature.json" {
			signed = true
		}

		hdrCopy := *hdr
		entries = append(entries, tarEntry{hdr: &hdrCopy, body: body})
	}

	// 仅对无签名包重打 app.tgz 并刷新 manifest 的 checksum；签名包保持文件内容逐字节不变
	if !signed {
		var appMD5 string
		for i := range entries {
			if entries[i].hdr.Name == "app.tgz" {
				entries[i].body = repackApp(entries[i].body)
				entries[i].hdr.Size = int64(len(entries[i].body))
				sum := md5.Sum(entries[i].body)
				appMD5 = hex.EncodeToString(sum[:])
			}
		}
		if appMD5 != "" {
			for i := range entries {
				if entries[i].hdr.Name == "manifest" {
					entries[i].body = updateManifestChecksum(entries[i].body, appMD5)
					entries[i].hdr.Size = int64(len(entries[i].body))
				}
			}
		}
	}

	var out bytes.Buffer
	gw := gzip.NewWriter(&out)
	tw := tar.NewWriter(gw)

	for _, e := range entries {
		if err := tw.WriteHeader(e.hdr); err != nil {
			panic(err)
		}
		if e.hdr.Typeflag == tar.TypeReg {
			if _, err := tw.Write(e.body); err != nil {
				panic(err)
			}
		}
	}

	if err := tw.Close(); err != nil {
		panic(err)
	}
	if err := gw.Close(); err != nil {
		panic(err)
	}

	if err := os.WriteFile(os.Args[2], out.Bytes(), 0o644); err != nil {
		panic(err)
	}
	if signed {
		fmt.Println("fixed (signed, preserved content hashes) ->", os.Args[2])
	} else {
		fmt.Println("fixed (unsigned) ->", os.Args[2])
	}
}

func updateManifestChecksum(manifest []byte, md5Hex string) []byte {
	lines := strings.Split(string(manifest), "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "checksum") {
			if idx := strings.Index(line, "="); idx >= 0 {
				prefix := line[:idx+1]
				hasCR := strings.HasSuffix(line, "\r")
				updated := prefix + " " + md5Hex
				if hasCR {
					updated += "\r"
				}
				lines[i] = updated
			}
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

// repackApp 重打内层 app.tgz：目录与 varmail 二进制 0755，其余 0644
func repackApp(data []byte) []byte {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		panic(err)
	}
	atr := tar.NewReader(zr)

	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	atw := tar.NewWriter(gw)

	for {
		hdr, err := atr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(err)
		}
		body, err := io.ReadAll(atr)
		if err != nil {
			panic(err)
		}

		if hdr.Typeflag == tar.TypeDir {
			hdr.Mode = 0o755
		} else if path.Base(hdr.Name) == "varmail" {
			hdr.Mode = 0o755
		} else {
			hdr.Mode = 0o644
		}

		if err := atw.WriteHeader(hdr); err != nil {
			panic(err)
		}
		if hdr.Typeflag == tar.TypeReg {
			if _, err := atw.Write(body); err != nil {
				panic(err)
			}
		}
	}

	if err := atw.Close(); err != nil {
		panic(err)
	}
	if err := gw.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
