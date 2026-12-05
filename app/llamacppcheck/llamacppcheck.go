// Package llamacppcheck checks for newer llama.cpp releases from unslothai/llama.cpp.
// It has no cgo dependencies, so it can be tested on Linux and macOS.
package llamacppcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// GitHub API endpoint for unslothai/llama.cpp releases
	ReleasesURL = "https://api.github.com/repos/unslothai/llama.cpp/releases"
	LatestURL   = ReleasesURL + "/latest"

	// Check cadence: every 6 hours (background refresh for long-running apps)
	CheckInterval = 6 * time.Hour

	// Initial delay: 15 seconds after app start (offset from fork updater's 3s)
	InitialDelay = 15 * time.Second

	// Fallback releases list size when /latest returns non-conforming tag
	ReleasesPageSize = 10
)

// BuildNumberRegexp matches the leading build number in llama.cpp tags.
// Anchored with ^b to reject non-conforming tags like "llama-prebuilt-master-<sha>".
var BuildNumberRegexp = regexp.MustCompile(`^b([0-9]+)(?:-|$)`)

// BuildNumber extracts the upstream llama.cpp build number from a tag.
// Handles both fork format ("b11724-unsloth-ds41") and unsloth format ("b12966-mix-e49c75f").
// Returns the build number and true if the tag matches, or 0 and false otherwise.
func BuildNumber(tag string) (uint64, bool) {
	m := BuildNumberRegexp.FindStringSubmatch(strings.TrimSpace(tag))
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseUint(m[1], 10, 64)
	return n, err == nil
}

// IsNewer reports whether latest is a newer llama.cpp build than current.
// Compares only the numeric build prefix, ignoring suffixes like "-unsloth-ds41" or "-mix-<sha>".
// Returns true if latest > current, false otherwise.
func IsNewer(latest, current string) bool {
	latestNum, latestOK := BuildNumber(latest)
	currentNum, currentOK := BuildNumber(current)

	if !latestOK || !currentOK {
		slog.Debug("unable to parse build numbers", "latest", latest, "current", current)
		return false
	}

	return latestNum > currentNum
}

// State represents the persisted checker state.
type State struct {
	LastChecked  time.Time `json:"lastChecked"`
	LastKnownTag string    `json:"lastKnownTag"`
	ETag         string    `json:"etag"`
	DismissedTag string    `json:"dismissedTag"`
}

// LoadState reads the state from a JSON file.
// Returns a zero State if the file doesn't exist or is invalid.
func LoadState(path string) (State, error) {
	var state State

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return state, nil // No error for missing file
		}
		return state, fmt.Errorf("read state file: %w", err)
	}

	if len(data) == 0 {
		return state, nil // Empty file, return zero state
	}

	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("parse state file: %w", err)
	}

	return state, nil
}

// SaveState writes the state to a JSON file.
func SaveState(path string, state State) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}

	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write state file: %w", err)
	}

	return nil
}

// DefaultStatePath returns the default path for the state file.
func DefaultStatePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "ollama", "llamacpp-update.json")
	}
	return filepath.Join(home, ".ollama", "llamacpp-update.json")
}

// Checker periodically checks for newer llama.cpp releases.
type Checker struct {
	CurrentTag string // Current llama.cpp tag (e.g. "b11724-unsloth-ds41")
	StatePath  string // Path to state file (defaults to DefaultStatePath())
	Client     *http.Client
	OnUpdate   func(latestTag, releaseURL string) // Called when a newer release is found
	OnLatest   func(latestTag string)             // Called on every evaluation with the latest known tag

	// EffectiveCurrent optionally overrides CurrentTag for update comparison.
	// When set (e.g. to account for an installed backend override), it is
	// consulted on every evaluation and its result is compared against the
	// latest release instead of the static CurrentTag.
	EffectiveCurrent func() string
}

// effectiveTag returns the tag the latest release is compared against.
func (c *Checker) effectiveTag() string {
	if c.EffectiveCurrent != nil {
		if tag := c.EffectiveCurrent(); tag != "" {
			return tag
		}
	}
	return c.CurrentTag
}

// GitHubRelease represents a GitHub release API response.
type GitHubRelease struct {
	TagName     string    `json:"tag_name"`
	HtmlURL     string    `json:"html_url"`
	PublishedAt time.Time `json:"published_at"`
}

// Start begins the background checker loop.
// It blocks until the context is cancelled.
// On startup:
//  1. Waits for InitialDelay (15s) to offset from fork updater
//  2. Evaluates cached state immediately (zero network requests)
//  3. Checks GitHub for latest release
//  4. Refreshes every CheckInterval (6h)
func (c *Checker) Start(ctx context.Context) {
	if c.Client == nil {
		c.Client = http.DefaultClient
	}
	if c.StatePath == "" {
		c.StatePath = DefaultStatePath()
	}

	// Initial delay to offset from fork updater's 3s check
	select {
	case <-ctx.Done():
		return
	case <-time.After(InitialDelay):
	}

	state, err := LoadState(c.StatePath)
	if err != nil {
		slog.Warn("llamacppcheck: failed to load state", "error", err)
	}

	// Immediately evaluate cached state on startup (zero network requests)
	if state.LastKnownTag != "" {
		c.evaluateAndUpdate(state, false)
	}

	// Perform first network check
	c.checkAndSave(ctx, &state)

	// Background refresh loop
	ticker := time.NewTicker(CheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			slog.Debug("llamacppcheck: stopping")
			return
		case <-ticker.C:
			c.checkAndSave(ctx, &state)
		}
	}
}

// checkAndSave performs a GitHub check and persists the updated state.
func (c *Checker) checkAndSave(ctx context.Context, state *State) {
	latestTag, _, etag, err := c.fetchLatestRelease(ctx, state.ETag)
	if err != nil {
		// On error (403/429/network), log and back off to next interval
		// Still update LastChecked so restarts don't hammer a rate-limited IP
		slog.Warn("llamacppcheck: failed to check GitHub", "error", err)
		state.LastChecked = time.Now()
		if saveErr := SaveState(c.StatePath, *state); saveErr != nil {
			slog.Warn("llamacppcheck: failed to save state", "error", saveErr)
		}
		return
	}

	if latestTag == "" {
		// 304 Not Modified, nothing to do
		slog.Debug("llamacppcheck: release unchanged (304)")
		return
	}

	// Update state with new information
	state.LastChecked = time.Now()
	state.LastKnownTag = latestTag
	state.ETag = etag

	if saveErr := SaveState(c.StatePath, *state); saveErr != nil {
		slog.Warn("llamacppcheck: failed to save state", "error", saveErr)
	}

	// Evaluate and notify if newer
	c.evaluateAndUpdate(*state, true)
}

// evaluateAndUpdate checks if the latest tag is newer and notifies via callback.
func (c *Checker) evaluateAndUpdate(state State, notify bool) {
	// Report the latest known tag regardless of update status so UI can
	// display it (settings row, install target).
	if c.OnLatest != nil && state.LastKnownTag != "" {
		c.OnLatest(state.LastKnownTag)
	}

	current := c.effectiveTag()
	if current == "" {
		slog.Debug("llamacppcheck: no current tag, skipping evaluation")
		return
	}

	if !IsNewer(state.LastKnownTag, current) {
		slog.Debug("llamacppcheck: no update available",
			"latest", state.LastKnownTag,
			"current", current)
		return
	}

	// Check if this tag was previously dismissed
	if state.DismissedTag == state.LastKnownTag {
		slog.Debug("llamacppcheck: update dismissed by user", "tag", state.LastKnownTag)
		return
	}

	slog.Info("llamacppcheck: newer llama.cpp release available",
		"latest", state.LastKnownTag,
		"current", current)

	if notify && c.OnUpdate != nil {
		// We don't have the URL in cached state, so use a generic releases URL
		// The UI can construct the specific release URL from the tag if needed
		releaseURL := ReleasesURL + "/latest"
		c.OnUpdate(state.LastKnownTag, releaseURL)
	}
}

// DismissCurrent marks the latest known tag as dismissed and persists it.
// Subsequent evaluations suppress notification while LastKnownTag == DismissedTag;
// a newer release re-notifies.
func (c *Checker) DismissCurrent() {
	if c.StatePath == "" {
		c.StatePath = DefaultStatePath()
	}

	state, err := LoadState(c.StatePath)
	if err != nil {
		slog.Warn("llamacppcheck: failed to load state for dismissal", "error", err)
	}

	if state.LastKnownTag == "" {
		slog.Debug("llamacppcheck: nothing to dismiss (no known tag)")
		return
	}

	state.DismissedTag = state.LastKnownTag
	if err := SaveState(c.StatePath, state); err != nil {
		slog.Warn("llamacppcheck: failed to persist dismissal", "error", err)
		return
	}

	slog.Info("llamacppcheck: update dismissed", "tag", state.DismissedTag)
}

// fetchLatestRelease queries GitHub for the latest llama.cpp release.
// Returns tag, URL, ETag, and error. If etag is provided and matches, returns 304 (empty tag, nil error).
func (c *Checker) fetchLatestRelease(ctx context.Context, etag string) (tag, url, newEtag string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, LatestURL, nil)
	if err != nil {
		return "", "", "", fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ollama-app/llamacppcheck")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}

	resp, err := c.Client.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("fetch release: %w", err)
	}
	defer resp.Body.Close()

	// 304 Not Modified
	if resp.StatusCode == http.StatusNotModified {
		return "", "", etag, nil
	}

	// 403/429 rate limit
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return "", "", "", fmt.Errorf("GitHub API rate limit exceeded (status %d)", resp.StatusCode)
	}

	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var release GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return "", "", "", fmt.Errorf("decode response: %w", err)
	}

	// Check if tag matches our format
	if _, ok := BuildNumber(release.TagName); !ok {
		slog.Debug("llamacppcheck: /latest returned non-conforming tag, trying releases list",
			"tag", release.TagName)
		return c.fetchFromReleasesList(ctx)
	}

	newEtag = resp.Header.Get("ETag")
	return release.TagName, release.HtmlURL, newEtag, nil
}

// fetchFromReleasesList is a fallback when /latest returns a non-conforming tag.
// It fetches the recent releases list and finds the first one with a matching tag.
func (c *Checker) fetchFromReleasesList(ctx context.Context) (tag, url, etag string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s?per_page=%d", ReleasesURL, ReleasesPageSize), nil)
	if err != nil {
		return "", "", "", fmt.Errorf("create request: %w", err)
	}

	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ollama-app/llamacppcheck")

	resp, err := c.Client.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("fetch releases list: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var releases []GitHubRelease
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		return "", "", "", fmt.Errorf("decode response: %w", err)
	}

	// Find first release with a matching tag
	for _, release := range releases {
		if _, ok := BuildNumber(release.TagName); ok {
			return release.TagName, release.HtmlURL, resp.Header.Get("ETag"), nil
		}
	}

	return "", "", "", errors.New("no release with valid build number tag found in recent releases")
}