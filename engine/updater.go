package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	GitHubAPIURL         = "https://api.github.com/repos/bobberdolle1/unbound/releases/latest"
	Zapret2GitHubAPIURL  = "https://api.github.com/repos/bol-van/zapret2/releases/latest"
	HTTPTimeout          = 10 * time.Second
	BundledEngineVersion = "1.0.7"
)

// ComponentLocalState represents the locally installed version and status of a component without network access.
type ComponentLocalState struct {
	Component      ComponentType `json:"component"`
	Name           string        `json:"name"`
	CurrentVersion string        `json:"currentVersion"`
	Status         string        `json:"status"`
	StatusLabel    string        `json:"statusLabel"`
}

// SystemComponentState holds all local component versions available offline.
type SystemComponentState struct {
	Components []ComponentLocalState `json:"components"`
}

func localEngine() (string, string) {
	if runtime.GOOS == "darwin" {
		return "tpws", "72.13 · d437963"
	}
	return "Zapret 2", BundledEngineVersion
}

// GetSystemComponentState returns the local, non-network component versions.
func GetSystemComponentState() *SystemComponentState {
	engineName, engineVersion := localEngine()
	return &SystemComponentState{
		Components: []ComponentLocalState{
			{
				Component:      ComponentApp,
				Name:           "Приложение UNBOUND",
				CurrentVersion: "v" + normalizeVersion(Version),
				Status:         "installed",
				StatusLabel:    "Установлено",
			},
			{
				Component:      ComponentEngine,
				Name:           "Движок " + engineName,
				CurrentVersion: "v" + engineVersion,
				Status:         "installed",
				StatusLabel:    "Установлено",
			},
			{
				Component:      ComponentStrategies,
				Name:           "Каталог стратегий",
				CurrentVersion: StrategiesVersion,
				Status:         "installed",
				StatusLabel:    "Установлено",
			},
			{
				Component:      ComponentHostlists,
				Name:           "Списки обхода",
				CurrentVersion: "Локальные файлы",
				Status:         "local_only",
				StatusLabel:    "Обновляются отдельно",
			},
		},
	}
}

type ComponentType string

const (
	ComponentApp        ComponentType = "app"
	ComponentEngine     ComponentType = "engine"
	ComponentStrategies ComponentType = "strategies"
	ComponentHostlists  ComponentType = "hostlists"
)

// ComponentUpdateStatus represents the version and update state of an individual component.
type ComponentUpdateStatus struct {
	Component       ComponentType `json:"component"`
	Name            string        `json:"name"`
	CurrentVersion  string        `json:"currentVersion"`
	LatestVersion   string        `json:"latestVersion"`
	UpdateAvailable bool          `json:"updateAvailable"`
	LastChecked     time.Time     `json:"lastChecked"`
	Status          string        `json:"status"` // up_to_date, update_available, check_failed or local_only
	ReleaseURL      string        `json:"releaseUrl,omitempty"`
	Changelog       string        `json:"changelog,omitempty"`
	Error           string        `json:"error,omitempty"`
}

// SystemUpdateOverview aggregates the status of all application components.
type SystemUpdateOverview struct {
	LastChecked time.Time               `json:"lastChecked"`
	Components  []ComponentUpdateStatus `json:"components"`
}

var stableTag = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,7})\.(0|[1-9][0-9]{0,7})\.(0|[1-9][0-9]{0,7})$`)

type githubRelease struct {
	TagName    string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
}

// CheckAllComponents is read-only. Runtime binaries always come from verified
// embedded assets, never from a downloaded archive or a local backup folder.
func CheckAllComponents(ctx context.Context, appVersion string) (*SystemUpdateOverview, error) {
	return checkComponents(ctx, appVersion, updateClient())
}

func updateClient() *http.Client {
	return &http.Client{Timeout: HTTPTimeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func checkComponents(ctx context.Context, appVersion string, client *http.Client) (*SystemUpdateOverview, error) {
	now := time.Now()
	overview := &SystemUpdateOverview{LastChecked: now}
	for _, local := range GetSystemComponentState().Components {
		status := ComponentUpdateStatus{Component: local.Component, Name: local.Name, CurrentVersion: local.CurrentVersion, Status: "local_only"}
		var endpoint string
		switch local.Component {
		case ComponentApp:
			status.CurrentVersion = "v" + normalizeVersion(appVersion)
			endpoint = GitHubAPIURL
		case ComponentEngine:
			if runtime.GOOS != "darwin" {
				endpoint = Zapret2GitHubAPIURL
			}
		}
		if endpoint != "" {
			status.LastChecked = now
			tag, err := latestTag(ctx, client, endpoint)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err != nil {
				status.Status, status.Error = "check_failed", err.Error()
			} else if !stableTag.MatchString(status.CurrentVersion) {
				status.Status, status.Error = "check_failed", "неизвестная версия сборки"
			} else {
				status.LatestVersion = tag
				repo := strings.TrimSuffix(strings.TrimPrefix(endpoint, "https://api.github.com/repos/"), "/releases/latest")
				status.ReleaseURL = "https://github.com/" + repo + "/releases/tag/" + tag
				status.Status = "up_to_date"
				if compareVersions(normalizeVersion(tag), normalizeVersion(status.CurrentVersion)) > 0 {
					status.UpdateAvailable = true
					status.Status = "update_available"
				}
			}
		}
		overview.Components = append(overview.Components, status)
	}
	return overview, nil
}

func latestTag(ctx context.Context, client *http.Client, endpoint string) (string, error) {
	body, err := fetchUpdateData(ctx, client, endpoint, 1<<20)
	if err != nil {
		return "", err
	}
	var release githubRelease
	if err := json.Unmarshal(body, &release); err != nil || release.Draft || release.Prerelease || !stableTag.MatchString(release.TagName) {
		return "", errors.New("GitHub: некорректные данные релиза")
	}
	return release.TagName, nil
}

func fetchUpdateData(ctx context.Context, client *http.Client, endpoint string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent())
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("GitHub: превышен размер ответа")
	}
	return body, nil
}

// VerifyFileSHA256 computes SHA256 of a file and compares it to an expected hex digest.
func VerifyFileSHA256(filePath, expectedHash string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, f); err != nil {
		return err
	}
	calculated := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(calculated, strings.TrimSpace(expectedHash)) {
		return fmt.Errorf("SHA256 mismatch: calculated %s, expected %s", calculated, expectedHash)
	}
	return nil
}

func compareVersions(v1, v2 string) int {
	a, b := strings.Split(v1, "."), strings.Split(v2, ".")
	for i := range max(len(a), len(b)) {
		var x, y int
		if i < len(a) {
			x, _ = strconv.Atoi(a[i])
		}
		if i < len(b) {
			y, _ = strconv.Atoi(b[i])
		}
		if x < y {
			return -1
		}
		if x > y {
			return 1
		}
	}
	return 0
}

func normalizeVersion(version string) string {
	version = strings.TrimPrefix(version, "v")
	version = strings.TrimPrefix(version, "V")
	return strings.TrimSpace(version)
}
