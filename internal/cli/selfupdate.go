package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ReleaseDownloadURL is where release assets are, followed by the tag.
const ReleaseDownloadURL = "https://github.com/zelmario/dblaunch/releases/download/"

// releaseArchive names the archive of this OS and CPU, as GoReleaser
// publishes it: dblaunch_Linux_x86_64.tar.gz, dblaunch_Windows_arm64.zip.
func releaseArchive(goos, goarch string) string {
	arch := goarch
	if arch == "amd64" {
		arch = "x86_64"
	}
	ext := "tar.gz"
	if goos == "windows" {
		ext = "zip"
	}
	return fmt.Sprintf("dblaunch_%s_%s.%s", strings.ToUpper(goos[:1])+goos[1:], arch, ext)
}

// selfUpdate replaces the running binary with the one of release tag. The
// archive is checked against the release's checksums.txt, and the new
// binary must answer --version before it takes the old one's place.
func selfUpdate(ctx context.Context, tag string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return "", err
	}
	name := releaseArchive(runtime.GOOS, runtime.GOARCH)
	base := ReleaseDownloadURL + tag + "/"
	sums, err := download(ctx, base+"checksums.txt")
	if err != nil {
		return "", err
	}
	want := ""
	for _, line := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[1] == name {
			want = f[0]
		}
	}
	if want == "" {
		return "", fmt.Errorf("release %s has no %s", tag, name)
	}
	archive, err := download(ctx, base+name)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(archive)
	if hex.EncodeToString(sum[:]) != want {
		return "", fmt.Errorf("%s: SHA-256 does not match checksums.txt", name)
	}
	bin, err := extractBinary(archive, runtime.GOOS == "windows")
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}

	// Write next to the binary, so the final rename stays on one file system.
	tmp := exe + ".new"
	if err := os.WriteFile(tmp, bin, 0o755); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	out, err := exec.CommandContext(ctx, tmp, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("the new binary does not run: %w", err)
	}
	if runtime.GOOS == "windows" {
		// A running .exe cannot be replaced, only renamed.
		old := exe + ".old"
		_ = os.Remove(old)
		if err := os.Rename(exe, old); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, exe); err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func download(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 200<<20))
}

// extractBinary returns the dblaunch binary of a release archive.
func extractBinary(archive []byte, isZip bool) ([]byte, error) {
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == "dblaunch.exe" {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(rc)
			}
		}
		return nil, errors.New("no dblaunch.exe inside")
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("no dblaunch inside")
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == "dblaunch" {
			return io.ReadAll(tr)
		}
	}
}
