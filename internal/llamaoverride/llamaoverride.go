// Package llamaoverride manages the on-disk layout for user-installed
// llama.cpp backend overrides.
//
// The fork bundles a llama-server binary inside the app. When the user
// installs a newer llama.cpp release (e.g. from unslothai/llama.cpp), it is
// extracted to a versioned directory under the override root and selected via
// an "active" pointer file. The bundled backend remains the fallback: removing
// or clearing the active pointer reverts to it.
//
// Layout:
//
//	~/.ollama/llama-server/
//	├── active                      # text file containing the active tag
//	├── b12966-mix-e49c75f/         # extracted release (llama-server + dylibs)
//	│   ├── llama-server
//	│   └── *.dylib
//	└── b13000-mix-.../             # other installed versions (inactive)
package llamaoverride

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	// DirName is the directory under ~/.ollama holding overrides.
	DirName = "llama-server"
	// ActiveFileName is the pointer file selecting the active override tag.
	ActiveFileName = "active"
)

// BinaryName returns the llama-server executable name for the current OS.
func BinaryName() string {
	if runtime.GOOS == "windows" {
		return "llama-server.exe"
	}
	return "llama-server"
}

// RootDir returns the override root (~/.ollama/llama-server).
func RootDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("home dir: %w", err)
	}
	return filepath.Join(home, ".ollama", DirName), nil
}

// VersionDir returns the directory for a specific release tag.
func VersionDir(tag string) (string, error) {
	if tag == "" || strings.ContainsAny(tag, `/\`) {
		return "", fmt.Errorf("invalid tag %q", tag)
	}
	root, err := RootDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, tag), nil
}

// ActiveTag returns the tag selected by the active pointer file, or "" if no
// override is active or the pointer is unreadable.
func ActiveTag() string {
	root, err := RootDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(root, ActiveFileName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// ActiveDir returns the override directory that should take precedence over
// the bundled backend, or "" if none is active or the directory lacks a
// llama-server binary. Callers treat "" as "use the bundled backend".
func ActiveDir() string {
	tag := ActiveTag()
	if tag == "" {
		return ""
	}
	dir, err := VersionDir(tag)
	if err != nil {
		return ""
	}
	if _, err := os.Stat(filepath.Join(dir, BinaryName())); err != nil {
		return ""
	}
	return dir
}

// SetActive writes the active pointer file, selecting tag as the override.
func SetActive(tag string) error {
	dir, err := VersionDir(tag)
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, BinaryName())); err != nil {
		return fmt.Errorf("override %q has no %s: %w", tag, BinaryName(), err)
	}
	root, err := RootDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create override root: %w", err)
	}
	if err := os.WriteFile(filepath.Join(root, ActiveFileName), []byte(tag), 0o644); err != nil {
		return fmt.Errorf("write active pointer: %w", err)
	}
	return nil
}

// ClearActive removes the active pointer, reverting to the bundled backend.
// Installed version directories are left in place.
func ClearActive() error {
	root, err := RootDir()
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(root, ActiveFileName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove active pointer: %w", err)
	}
	return nil
}

// InstalledTags lists installed override version directories.
func InstalledTags() ([]string, error) {
	root, err := RootDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var tags []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, e.Name(), BinaryName())); err == nil {
			tags = append(tags, e.Name())
		}
	}
	return tags, nil
}