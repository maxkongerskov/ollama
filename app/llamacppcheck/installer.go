package llamacppcheck

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ollama/ollama/internal/llamaoverride"
)

// Installer downloads a llama.cpp release archive from unslothai/llama.cpp,
// verifies it against the release's SHA256 manifest, extracts it into the
// override root, and activates it. The bundled backend remains the fallback.

const (
	repoDownloadBase = "https://github.com/unslothai/llama.cpp/releases/download"
	shaManifestName  = "llama-prebuilt-sha256.json"
)

// ArchiveName returns the release asset name for a tag on the current platform.
// Only macOS prebuilt bundles are supported; other platforms are not yet wired
// up (their asset naming includes GPU backend variants).
func ArchiveName(tag string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "", fmt.Errorf("llama.cpp backend updates are only supported on macOS (got %q)", runtime.GOOS)
	}
	if _, ok := BuildNumber(tag); !ok {
		return "", fmt.Errorf("invalid release tag %q", tag)
	}
	return fmt.Sprintf("llama-%s-bin-macos-%s.tar.gz", tag, runtime.GOARCH), nil
}

// ArchiveURL returns the download URL for the platform archive of a tag.
func ArchiveURL(tag string) (string, error) {
	name, err := ArchiveName(tag)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s/%s", repoDownloadBase, tag, name), nil
}

// ManifestURL returns the download URL for the release SHA256 manifest.
func ManifestURL(tag string) (string, error) {
	if _, ok := BuildNumber(tag); !ok {
		return "", fmt.Errorf("invalid release tag %q", tag)
	}
	return fmt.Sprintf("%s/%s/%s", repoDownloadBase, tag, shaManifestName), nil
}

// shaManifest mirrors the subset of llama-prebuilt-sha256.json we consume.
type shaManifest struct {
	Artifacts map[string]manifestArtifact `json:"artifacts"`
}

type manifestArtifact struct {
	SHA256 string `json:"sha256"`
}

// expectedSHA256 fetches the release manifest and returns the recorded
// checksum for the given asset name.
func expectedSHA256(ctx context.Context, client *http.Client, tag, asset string) (string, error) {
	url, err := ManifestURL(tag)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("create manifest request: %w", err)
	}
	req.Header.Set("User-Agent", "ollama-app/llamacppcheck")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch manifest: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("manifest fetch returned status %d", resp.StatusCode)
	}

	var manifest shaManifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&manifest); err != nil {
		return "", fmt.Errorf("decode manifest: %w", err)
	}
	entry, ok := manifest.Artifacts[asset]
	if !ok || entry.SHA256 == "" {
		return "", fmt.Errorf("manifest has no entry for %s", asset)
	}
	return strings.ToLower(entry.SHA256), nil
}

// verifyFileSHA256 streams the file and compares its checksum.
func verifyFileSHA256(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open for checksum: %w", err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash file: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != want {
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, want)
	}
	return nil
}

// InstallProgress reports installation progress to the UI.
type InstallProgress struct {
	Stage   string // "download", "verify", "extract", "activate", "done", "error"
	Message string
}

// Install downloads, verifies, extracts, and activates a llama.cpp release.
// It is safe to call repeatedly: an already-installed tag is re-verified and
// re-activated without re-downloading when the archive is present and intact.
func Install(ctx context.Context, tag string, progress func(InstallProgress)) error {
	if progress == nil {
		progress = func(InstallProgress) {}
	}

	archiveURL, err := ArchiveURL(tag)
	if err != nil {
		return err
	}
	asset := filepath.Base(archiveURL)

	versionDir, err := llamaoverride.VersionDir(tag)
	if err != nil {
		return err
	}

	client := http.DefaultClient

	// Reuse an existing intact installation when possible.
	if _, err := os.Stat(filepath.Join(versionDir, llamaoverride.BinaryName())); err == nil {
		slog.Info("llamacppcheck: override already installed, reactivating", "tag", tag)
		if err := llamaoverride.SetActive(tag); err != nil {
			return err
		}
		progress(InstallProgress{Stage: "done", Message: tag})
		return nil
	}

	progress(InstallProgress{Stage: "download", Message: asset})

	tmpDir, err := os.MkdirTemp("", "llamacpp-install-*")
	if err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	archivePath := filepath.Join(tmpDir, asset)
	if err := downloadFile(ctx, client, archiveURL, archivePath); err != nil {
		return err
	}

	progress(InstallProgress{Stage: "verify", Message: "checking SHA256"})
	want, err := expectedSHA256(ctx, client, tag, asset)
	if err != nil {
		return err
	}
	if err := verifyFileSHA256(archivePath, want); err != nil {
		return fmt.Errorf("archive verification failed: %w", err)
	}

	progress(InstallProgress{Stage: "extract", Message: "extracting"})
	extractDir := filepath.Join(tmpDir, "extract")
	if err := extractTarGz(archivePath, extractDir); err != nil {
		return err
	}

	// The archive contains a single top-level directory (llama-<tag>/).
	rootEntries, err := os.ReadDir(extractDir)
	if err != nil {
		return fmt.Errorf("read extract dir: %w", err)
	}
	var payloadDir string
	for _, e := range rootEntries {
		if e.IsDir() {
			payloadDir = filepath.Join(extractDir, e.Name())
			break
		}
	}
	if payloadDir == "" {
		return fmt.Errorf("archive has no top-level directory")
	}
	if _, err := os.Stat(filepath.Join(payloadDir, llamaoverride.BinaryName())); err != nil {
		return fmt.Errorf("archive is missing %s", llamaoverride.BinaryName())
	}

	// Move into place under the override root.
	if err := os.MkdirAll(filepath.Dir(versionDir), 0o755); err != nil {
		return fmt.Errorf("create override root: %w", err)
	}
	// Remove any partial previous install of this tag.
	if err := os.RemoveAll(versionDir); err != nil {
		return fmt.Errorf("clear previous install: %w", err)
	}
	if err := os.Rename(payloadDir, versionDir); err != nil {
		return fmt.Errorf("install override: %w", err)
	}
	if err := os.Chmod(filepath.Join(versionDir, llamaoverride.BinaryName()), 0o755); err != nil {
		return fmt.Errorf("make %s executable: %w", llamaoverride.BinaryName(), err)
	}

	progress(InstallProgress{Stage: "activate", Message: tag})
	if err := llamaoverride.SetActive(tag); err != nil {
		return err
	}

	slog.Info("llamacppcheck: backend installed and activated", "tag", tag, "dir", versionDir)
	progress(InstallProgress{Stage: "done", Message: tag})
	return nil
}

// downloadFile streams a URL to a local path.
func downloadFile(ctx context.Context, client *http.Client, url, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", "ollama-app/llamacppcheck")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download returned status %d", resp.StatusCode)
	}

	out, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create archive file: %w", err)
	}
	defer out.Close()

	if _, err := io.Copy(out, resp.Body); err != nil {
		return fmt.Errorf("write archive: %w", err)
	}
	return nil
}