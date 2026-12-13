package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestVersionComparison(t *testing.T) {
	tests := []struct {
		v1       string
		v2       string
		expected int
	}{
		{"v1.0.0", "v1.0.1", -1},
		{"v1.0.1", "v1.0.0", 1},
		{"v1.0.0", "v1.0.0", 0},
		{"v2.0.0", "v1.9.9", 1},
		{"v1.2.3", "v1.2.10", -1},
		{"v10.0.0", "v2.0.0", 1},
	}

	for _, tt := range tests {
		v1Norm := normalizeVersion(tt.v1)
		v2Norm := normalizeVersion(tt.v2)
		result := compareVersions(v1Norm, v2Norm)
		if result != tt.expected {
			t.Errorf("compareVersions(%s, %s) = %d, expected %d", tt.v1, tt.v2, result, tt.expected)
		}
	}
}

type updateTransport func(*http.Request) (*http.Response, error)

func (f updateTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func updateResponse(status int, content string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(content)), Header: make(http.Header)}
}

func TestUpdateRejectsInvalidMetadata(t *testing.T) {
	for _, body := range []string{
		`{}`, `{"tag_name":"v1.0.0-rc1"}`, `{"tag_name":"../v2"}`, `{"tag_name":"v2.1.3","draft":true}`,
		`{"tag_name":"v2.1.3","prerelease":true}`, `{"tag_name":"v1.2.3"}{}`, `{"tag_name":"v1.2.3"}` + strings.Repeat(" ", 1<<20),
	} {
		client := updateClient()
		client.Transport = updateTransport(func(*http.Request) (*http.Response, error) { return updateResponse(200, body), nil })
		if _, err := latestTag(t.Context(), client, GitHubAPIURL); err == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
	client := updateClient()
	calls := 0
	client.Transport = updateTransport(func(*http.Request) (*http.Response, error) {
		calls++
		res := updateResponse(302, "")
		res.Header.Set("Location", "https://example.org/")
		return res, nil
	})
	if _, err := latestTag(t.Context(), client, GitHubAPIURL); err == nil || calls != 1 {
		t.Fatalf("release redirect followed: calls=%d err=%v", calls, err)
	}
}

func TestVerifyFileSHA256RealFile(t *testing.T) {
	tempDir := t.TempDir()
	filePath := filepath.Join(tempDir, "test.bin")
	data := []byte("hello world sha256 test")
	if err := os.WriteFile(filePath, data, 0644); err != nil {
		t.Fatal(err)
	}

	h := sha256.Sum256(data)
	expectedHex := hex.EncodeToString(h[:])

	// Valid match
	if err := VerifyFileSHA256(filePath, expectedHex); err != nil {
		t.Errorf("Expected valid SHA256, got error: %v", err)
	}

	// Case insensitive match
	if err := VerifyFileSHA256(filePath, strings.ToUpper(expectedHex)); err != nil {
		t.Errorf("Expected case-insensitive match, got error: %v", err)
	}

	// Mismatch
	if err := VerifyFileSHA256(filePath, "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"); err == nil {
		t.Error("Expected SHA256 mismatch error, got nil")
	}
}

func TestCheckAllComponentsReturnsOverview(t *testing.T) {
	client := updateClient()
	client.Transport = updateTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case GitHubAPIURL:
			return updateResponse(200, `{"tag_name":"v0.10.0","html_url":"https://example.org/"}`), nil
		case Zapret2GitHubAPIURL:
			return updateResponse(403, ""), nil
		default:
			t.Fatalf("unexpected URL: %s", req.URL)
			return nil, nil
		}
	})
	overview, err := checkComponents(t.Context(), "0.9.0", client)
	if err != nil || len(overview.Components) != 4 {
		t.Fatalf("%v %v", overview, err)
	}
	for _, c := range overview.Components {
		switch c.Component {
		case ComponentApp:
			if !c.UpdateAvailable || c.ReleaseURL != "https://github.com/bobberdolle1/unbound/releases/tag/v0.10.0" {
				t.Fatalf("app: %+v", c)
			}
		case ComponentEngine:
			if runtime.GOOS != "darwin" && c.Status != "check_failed" {
				t.Fatalf("engine: %+v", c)
			}
		default:
			if c.Status != "local_only" || c.LatestVersion != "" {
				t.Fatalf("unverified: %+v", c)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := checkComponents(ctx, "0.9.0", client); err != context.Canceled {
		t.Fatalf("cancel: %v", err)
	}
}

func TestGetSystemComponentStateOffline(t *testing.T) {
	restore := SetConfigDirForTest(t.TempDir())
	defer restore()
	state := GetSystemComponentState()
	if state == nil {
		t.Fatal("GetSystemComponentState() returned nil")
	}
	if len(state.Components) != 4 {
		t.Fatalf("Expected 4 components, got %d", len(state.Components))
	}

	compMap := make(map[ComponentType]ComponentLocalState)
	for _, c := range state.Components {
		compMap[c.Component] = c
		if c.StatusLabel == "" {
			t.Errorf("Component %s has empty StatusLabel", c.Component)
		}
	}

	expectedAppVer := "v" + normalizeVersion(Version)
	if compMap[ComponentApp].CurrentVersion != expectedAppVer {
		t.Errorf("App version = %s; want %s", compMap[ComponentApp].CurrentVersion, expectedAppVer)
	}
	expectedEngineVer := "v" + BundledEngineVersion
	if runtime.GOOS == "darwin" {
		if !strings.Contains(compMap[ComponentEngine].Name, "tpws") {
			t.Fatal("wrong macOS engine")
		}
	} else if compMap[ComponentEngine].CurrentVersion != expectedEngineVer {
		t.Errorf("Engine version = %s; want %s", compMap[ComponentEngine].CurrentVersion, expectedEngineVer)
	}
	if compMap[ComponentStrategies].CurrentVersion != "2026.09.04" {
		t.Errorf("Strategies version = %s; want 2026.09.04", compMap[ComponentStrategies].CurrentVersion)
	}
	if compMap[ComponentHostlists].Status != "local_only" {
		t.Errorf("missing lists must not be reported as synchronized: %+v", compMap[ComponentHostlists])
	}
}
