package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWriteFileAtomicVerifiedReplacesExistingAsset(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winws2.exe")
	if err := os.WriteFile(target, []byte("untrusted"), 0600); err != nil {
		t.Fatal(err)
	}

	trusted := []byte("trusted engine")
	expected := testSHA256(trusted)
	if err := writeFileAtomicVerified(target, trusted, 0700, expected); err != nil {
		t.Fatalf("writeFileAtomicVerified: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(trusted) {
		t.Fatalf("activated bytes = %q, want %q", got, trusted)
	}
}

func TestWriteFileAtomicVerifiedFailsClosed(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "winws2.exe")
	original := []byte("existing engine")
	if err := os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}

	if err := writeFileAtomicVerified(target, []byte("new engine"), 0700, strings.Repeat("0", 64)); err == nil {
		t.Fatal("expected staged hash mismatch")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("failed staging changed active file: got %q, want %q", got, original)
	}
}

func TestVerifyExtractedFilesDetectsTampering(t *testing.T) {
	path := filepath.Join(t.TempDir(), "asset.bin")
	trusted := []byte("trusted")
	if err := os.WriteFile(path, trusted, 0600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{path: testSHA256(trusted)}
	if err := verifyExtractedFiles(files); err != nil {
		t.Fatalf("trusted asset rejected: %v", err)
	}
	if err := os.WriteFile(path, []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyExtractedFiles(files); err == nil {
		t.Fatal("tampered asset passed verification")
	}
}

func TestDefaultListsPreserveExistingData(t *testing.T) {
	dir := t.TempDir()
	defer SetConfigDirForTest(dir)()
	if err := copyDefaultUserLists(); err != nil {
		t.Fatal(err)
	}
	lists, err := GetListsDir()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(lists)
	if err != nil || len(entries) < 2 {
		t.Fatalf("incomplete fresh install: %v %v", entries, err)
	}
	first := filepath.Join(lists, entries[0].Name())
	files := map[string]string{
		first:                                    "my.example\n",
		filepath.Join(lists, entries[1].Name()):  "",
		filepath.Join(dir, "custom_profile.lua"): "unfinished(",
		filepath.Join(dir, "securedns_windows_state.json"): `{"previous":"legacy"}`,
		filepath.Join(dir, "settings.json"):                `{"autoStart":true,"autoStartProfile":false,"defaultProfile":"Recommended (hostfakesplit)","secureDns":true,"favoriteProfiles":["Alternative 3 (multisplit SNI)"]}`,
	}
	for name, content := range files {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := copyDefaultUserLists(); err != nil {
		t.Fatal(err)
	}
	settings, err := GetSettings()
	if err != nil || !settings.AutoStart || settings.AutoStartProfile || !settings.SecureDNS ||
		settings.DefaultProfile != "Recommended (hostfakesplit)" || len(settings.FavoriteProfiles) != 1 ||
		settings.FavoriteProfiles[0] != "Alternative 3 (multisplit SNI)" {
		t.Fatalf("upgrade changed preferences: %+v %v", settings, err)
	}
	if source, err := LoadCustomScript(); err != nil || source != "unfinished(" {
		t.Fatalf("old Lua no longer editable: %q %v", source, err)
	}
	// Simulate a competing writer between the initial check and publication.
	data := []byte("default")
	if err := publishVerified(first, data, 0600, testSHA256(data), false); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if got, err := os.ReadFile(name); err != nil || string(got) != content {
			t.Fatalf("upgrade changed %s: %q %v", name, got, err)
		}
	}
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(first, 0700); err != nil {
		t.Fatal(err)
	}
	if err := copyDefaultUserLists(); err == nil {
		t.Fatal("directory accepted as list")
	}
	if err := writeFileAtomicVerified(first, data, 0600, testSHA256(data)); err == nil {
		t.Fatal("directory replaced by asset")
	}
	if info, err := os.Stat(first); err != nil || !info.IsDir() {
		t.Fatal("failed publication removed existing directory")
	}
}

func TestExtractAssetsUsesPrivateRuntime(t *testing.T) {
	defer SetConfigDirForTest(t.TempDir())()
	paths, err := extractAssets()
	if err != nil {
		t.Fatalf("ExtractAssets: %v", err)
	}
	defer os.RemoveAll(paths.RootDir)
	if filepath.Base(paths.RootDir) == "clearflow" {
		t.Fatalf("legacy predictable runtime path is still in use: %s", paths.RootDir)
	}
	if err := VerifyExtractedAssets(paths); err != nil {
		t.Fatalf("VerifyExtractedAssets: %v", err)
	}
	if runtime.GOOS == "windows" && paths.EngineSHA256 == "" {
		t.Fatal("Windows engine SHA-256 was not captured")
	}
}

func TestExtractAssetsLinuxRuntimeModes(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux runtime permissions")
	}
	paths, err := ExtractAssets()
	if err != nil {
		t.Fatal(err)
	}
	assertMode := func(path string, want os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Fatalf("%s mode = %o, want %o", path, got, want)
		}
	}
	assertMode(paths.RootDir, 0711)
	assertMode(paths.LuaDir, 0755)
	for _, entry := range mustReadDir(t, paths.LuaDir) {
		assertMode(filepath.Join(paths.LuaDir, entry.Name()), 0644)
	}
}

func mustReadDir(t *testing.T, path string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func testSHA256(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}
