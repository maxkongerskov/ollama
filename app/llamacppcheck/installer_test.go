package llamacppcheck

import (
	"archive/tar"
	compressgzip "compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestArchiveName(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS-specific asset naming")
	}
	got, err := ArchiveName("b12966-mix-e49c75f")
	if err != nil {
		t.Fatalf("ArchiveName failed: %v", err)
	}
	want := "llama-b12966-mix-e49c75f-bin-macos-arm64.tar.gz"
	if runtime.GOARCH != "arm64" {
		want = "llama-b12966-mix-e49c75f-bin-macos-" + runtime.GOARCH + ".tar.gz"
	}
	if got != want {
		t.Errorf("ArchiveName = %q, want %q", got, want)
	}

	if _, err := ArchiveName("llama-prebuilt-master-abc"); err == nil {
		t.Error("ArchiveName should reject non-conforming tags")
	}
	if _, err := ArchiveName(""); err == nil {
		t.Error("ArchiveName should reject empty tags")
	}
}

func TestArchiveURLAndManifestURL(t *testing.T) {
	url, err := ArchiveURL("b12966-mix-e49c75f")
	if err != nil {
		t.Fatalf("ArchiveURL failed: %v", err)
	}
	if url != "https://github.com/unslothai/llama.cpp/releases/download/b12966-mix-e49c75f/llama-b12966-mix-e49c75f-bin-macos-"+runtime.GOARCH+".tar.gz" {
		t.Errorf("unexpected ArchiveURL: %s", url)
	}

	murl, err := ManifestURL("b12966-mix-e49c75f")
	if err != nil {
		t.Fatalf("ManifestURL failed: %v", err)
	}
	if murl != "https://github.com/unslothai/llama.cpp/releases/download/b12966-mix-e49c75f/llama-prebuilt-sha256.json" {
		t.Errorf("unexpected ManifestURL: %s", murl)
	}
}

func TestVerifyFileSHA256(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "file.bin")
	content := []byte("hello llama.cpp")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(content)
	good := hex.EncodeToString(sum[:])

	if err := verifyFileSHA256(path, good); err != nil {
		t.Errorf("valid checksum rejected: %v", err)
	}
	if err := verifyFileSHA256(path, "0000000000000000000000000000000000000000000000000000000000000000"); err == nil {
		t.Error("invalid checksum accepted")
	}
}

func TestSafeJoin(t *testing.T) {
	base := t.TempDir()

	ok, err := safeJoin(base, "dir/file.txt")
	if err != nil {
		t.Errorf("valid path rejected: %v", err)
	}
	if filepath.Dir(ok) != filepath.Join(base, "dir") {
		t.Errorf("unexpected target %q", ok)
	}

	for _, bad := range []string{"../escape", "/absolute/path", "a/../../escape"} {
		if _, err := safeJoin(base, bad); err == nil {
			t.Errorf("safeJoin accepted escaping path %q", bad)
		}
	}
}

// buildTestArchive creates a minimal .tar.gz with the given files.
func buildTestArchive(t *testing.T, path string, files map[string][]byte, dirs []string) []string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	gz := compressgzip.NewWriter(f)
	tw := tar.NewWriter(gz)

	var names []string
	for _, d := range dirs {
		names = append(names, d)
		if err := tw.WriteHeader(&tar.Header{Name: d, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range files {
		names = append(names, name)
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return names
}

func TestExtractTarGz(t *testing.T) {
	tmp := t.TempDir()
	archive := filepath.Join(tmp, "test.tar.gz")
	dest := filepath.Join(tmp, "dest")

	buildTestArchive(t, archive,
		map[string][]byte{
			"llama-test/llama-server": []byte("#!/bin/fake\n"),
			"llama-test/libllama.dylib": []byte("dylib"),
		},
		[]string{"llama-test"})

	if err := extractTarGz(archive, dest); err != nil {
		t.Fatalf("extractTarGz failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dest, "llama-test", "llama-server"))
	if err != nil {
		t.Fatalf("extracted file missing: %v", err)
	}
	if string(data) != "#!/bin/fake\n" {
		t.Errorf("unexpected content %q", data)
	}
}

func TestExtractTarGzSymlinkPolicy(t *testing.T) {
	build := func(t *testing.T, linkname string) (archive, dest string) {
		t.Helper()
		tmp := t.TempDir()
		archive = filepath.Join(tmp, "test.tar.gz")
		dest = filepath.Join(tmp, "dest")
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		gz := compressgzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		if err := tw.WriteHeader(&tar.Header{Name: "pkg/llama-server", Typeflag: tar.TypeReg, Mode: 0o755, Size: 2}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte("xx"))
		if err := tw.WriteHeader(&tar.Header{Name: "pkg/libx.1.dylib", Typeflag: tar.TypeSymlink, Linkname: linkname}); err != nil {
			t.Fatal(err)
		}
		tw.Close()
		gz.Close()
		f.Close()
		return archive, dest
	}

	t.Run("safe relative symlink allowed", func(t *testing.T) {
		archive, dest := build(t, "libx.1.1.1.dylib")
		if err := extractTarGz(archive, dest); err != nil {
			t.Errorf("safe symlink rejected: %v", err)
		}
		target, err := os.Readlink(filepath.Join(dest, "pkg", "libx.1.dylib"))
		if err != nil {
			t.Fatal(err)
		}
		if target != "libx.1.1.1.dylib" {
			t.Errorf("link target = %q", target)
		}
	})

	t.Run("absolute symlink rejected", func(t *testing.T) {
		archive, dest := build(t, "/etc/passwd")
		if err := extractTarGz(archive, dest); err == nil {
			t.Error("absolute symlink target should be rejected")
		}
	})

	t.Run("traversing symlink rejected", func(t *testing.T) {
		archive, dest := build(t, "../../../etc/passwd")
		if err := extractTarGz(archive, dest); err == nil {
			t.Error("traversing symlink target should be rejected")
		}
	})
}

func TestExpectedSHA256(t *testing.T) {
	asset := "llama-b12966-mix-e49c75f-bin-macos-arm64.tar.gz"
	manifest := map[string]any{
		"artifacts": map[string]any{
			asset: map[string]any{"sha256": "ABCDEF1234567890"},
		},
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(manifest)
	}))
	defer server.Close()

	// Test the manifest parsing directly against the test server
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL, nil)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var m shaManifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	entry, ok := m.Artifacts[asset]
	if !ok {
		t.Fatal("missing artifact entry")
	}
	if entry.SHA256 != "ABCDEF1234567890" {
		t.Errorf("SHA256 = %q", entry.SHA256)
	}
}