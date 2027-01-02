package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/payload"
)

const (
	coreDownloadLimit = 128 << 20
	coreExtractLimit  = 512 << 20
	coreMemberLimit   = 256 << 20
)

// core-file is an installer command. The caller owns an empty private staging
// directory and removes it on any failure. No archive member supplies a host path.
func coreFile(args []string) error {
	switch {
	case len(args) == 1 && args[0] == "supports-awg-device-journal-v1":
		return nil
	case len(args) == 1 && (args[0] == "supports-github-releases" || args[0] == "supports-mieru-release" || args[0] == "supports-mtg-release" || args[0] == "supports-core-recipes"):
		return nil
	case len(args) == 2 && args[0] == "check-elf":
		return checkCoreELF(args[1])
	case len(args) == 2 && args[0] == "check-url":
		if _, ok := payload.GitHubReleaseFile(args[1]); !ok {
			return errors.New("expected a GitHub release asset; get fresh installation data from the panel")
		}
		return nil
	case len(args) == 5 && args[0] == "fetch":
		return fetchCoreFile(args[1], args[2], args[3], args[4])
	default:
		return errors.New("expected a supported release capability, check-elf, check-url or fetch <core> <asset-url> <sha256> <staging-directory>")
	}
}

func releaseRedirect(req *http.Request, via []*http.Request) error {
	u := req.URL
	if len(via) > 5 || u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return errors.New("release redirect denied")
	}
	switch u.Hostname() {
	case "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com":
		return nil
	case "github.com":
		if _, ok := payload.GitHubReleaseFile(u.String()); ok {
			return nil
		}
	}
	return errors.New("release redirect is outside GitHub release storage")
}

func fetchCoreFile(component, raw, sum, dir string) error {
	output := map[string]string{"xray": "xray", "hysteria": "hysteria", "singbox": "member", "mieru": "package.deb", "mtg": "member"}[component]
	if output == "" {
		return errors.New("unsupported release component")
	}
	file, valid := payload.GitHubReleaseFile(raw)
	if !valid {
		return errors.New("invalid release URL; get fresh installation data from the panel")
	}
	if component == "mtg" && !strings.HasSuffix(strings.ToLower(file), ".tar.gz") {
		return errors.New("MTProto requires a .tar.gz release asset")
	}
	if component == "mieru" {
		arch := core.MachineArch()
		if (arch != "amd64" && arch != "arm64") || !strings.HasSuffix(strings.ToLower(file), ".deb") {
			return errors.New("Mieru requires a Debian package for Linux/amd64 or Linux/arm64")
		}
	}
	if digest, err := hex.DecodeString(sum); err != nil || len(digest) != sha256.Size {
		return errors.New("release SHA-256 is missing or invalid")
	}
	client := &http.Client{Timeout: 5 * time.Minute, CheckRedirect: releaseRedirect}
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return errors.New("invalid release request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		// HTTP errors can include the short-lived CDN signature.
		return errors.New("GitHub release download or redirect failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > coreDownloadLimit {
		return errors.New("GitHub asset exceeds the download limit")
	}
	f, err := os.CreateTemp(dir, "download-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, coreDownloadLimit+1))
	closeErr := f.Close()
	if copyErr != nil || closeErr != nil || n > coreDownloadLimit || hex.EncodeToString(h.Sum(nil)) != sum {
		return errors.New("incomplete, oversized or mismatched release asset")
	}

	bin := filepath.Join(dir, output)
	switch component {
	case "xray":
		err = unpackXrayZIP(f.Name(), dir)
	case "singbox":
		err = unpackCoreTar(f.Name(), bin, "sing-box")
	case "mtg":
		err = unpackCoreTar(f.Name(), bin, "mtg")
	case "mieru":
		// The bootstrap inspects the Debian control fields and the packaged
		// executable before it lets dpkg install these verified bytes.
		return os.Rename(f.Name(), bin)
	case "hysteria":
		err = os.Rename(f.Name(), bin)
	}
	if err != nil {
		return err
	}
	return checkCoreELF(bin)
}

func checkCoreELF(path string) error {
	bin, err := elf.Open(path)
	if err != nil {
		return errors.New("the release does not contain an ELF executable")
	}
	defer bin.Close()
	arch := core.MachineArch()
	compatible := (arch == "amd64" && bin.Machine == elf.EM_X86_64 && bin.Class == elf.ELFCLASS64) ||
		(arch == "arm64" && bin.Machine == elf.EM_AARCH64 && bin.Class == elf.ELFCLASS64) ||
		(arch == "armv7" && bin.Machine == elf.EM_ARM && bin.Class == elf.ELFCLASS32)
	if !compatible || bin.Data != elf.ELFDATA2LSB || (bin.Type != elf.ET_EXEC && bin.Type != elf.ET_DYN) ||
		(bin.OSABI != elf.ELFOSABI_NONE && bin.OSABI != elf.ELFOSABI_LINUX) {
		return fmt.Errorf("the executable is incompatible with Linux/%s", arch)
	}
	return nil
}

func archiveName(raw string) (string, error) {
	name := strings.TrimSuffix(strings.TrimPrefix(raw, "./"), "/")
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errors.New("invalid release archive member name")
	}
	return name, nil
}

func writeCoreMember(dst string, src io.Reader, size int64) error {
	if size < 1 || size > coreMemberLimit {
		return errors.New("invalid release archive member size")
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(src, size+1))
	closeErr := f.Close()
	if copyErr != nil || n != size || closeErr != nil {
		return errors.New("invalid or incomplete release archive member")
	}
	return nil
}

// The upstream ZIP includes documentation and may include data files. Install
// only the fixed names the agent consumes; never run an upstream install script
// or extract the ZIP as root into the filesystem.
func unpackXrayZIP(path, dir string) error {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return errors.New("invalid Xray ZIP")
	}
	defer archive.Close()
	if len(archive.File) > 4096 {
		return errors.New("too many Xray ZIP members")
	}
	seen := make(map[string]bool)
	var total uint64
	for _, f := range archive.File {
		name, err := archiveName(f.Name)
		if err != nil || seen[name] || (!f.Mode().IsRegular() && !f.Mode().IsDir()) ||
			f.Flags&1 != 0 || f.UncompressedSize64 > coreMemberLimit {
			return errors.New("invalid, duplicated or unsupported Xray ZIP member")
		}
		seen[name] = true
		total += f.UncompressedSize64
		if total > coreExtractLimit {
			return errors.New("Xray ZIP exceeds its expanded size limit")
		}
		switch name {
		case "xray", "geoip.dat", "geosite.dat":
			if !f.Mode().IsRegular() {
				return errors.New("expected a regular Xray file")
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = writeCoreMember(filepath.Join(dir, name), rc, int64(f.UncompressedSize64))
			rc.Close()
			if err != nil {
				return err
			}
		}
	}
	if !seen["xray"] {
		return errors.New("Xray ZIP has no xray executable at its root")
	}
	return nil
}

func unpackCoreTar(path, dst, executable string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("invalid %s gzip archive", executable)
	}
	defer gz.Close()
	bounded := &io.LimitedReader{R: gz, N: coreExtractLimit + 1}
	tr := tar.NewReader(bounded)
	found := false
	for count := 0; ; count++ {
		h, err := tr.Next()
		if bounded.N == 0 || count > 4096 {
			return fmt.Errorf("%s archive exceeds its limits", executable)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid %s tar archive", executable)
		}
		if h.Typeflag == tar.TypeDir && (h.Name == "./" || h.Name == ".") {
			continue
		}
		name, err := archiveName(h.Name)
		if err != nil || (h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir) {
			return fmt.Errorf("invalid %s tar member", executable)
		}
		parts := strings.Split(name, "/")
		// sing-box accepts a flat or one-directory release. Historical mtg
		// layouts can nest further; only one regular mtg is ever written.
		if (executable == "sing-box" && len(parts) > 2) || parts[len(parts)-1] != executable || h.Typeflag != tar.TypeReg {
			continue
		}
		if found {
			return fmt.Errorf("archive contains multiple %s executables", executable)
		}
		if err := writeCoreMember(dst, tr, h.Size); err != nil {
			return err
		}
		found = true
	}
	if !found {
		return fmt.Errorf("%s executable is missing", executable)
	}
	return nil
}
