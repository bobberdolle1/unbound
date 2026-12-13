package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/pe"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unbound/engine"
	"unbound/engine/providers"
)

var windowsLaunchers = map[string]string{
	"general_recommended.cmd":     "rec",
	"general_autotune.cmd":        "--autotune",
	"general_universal.cmd":       "universal",
	"general_alt1_multisplit.cmd": "alt1",
	"general_alt2_fake_tls.cmd":   "alt2",
	"service_control.cmd":         "--control",
}

func TestWindowsPackagingLaunchers(t *testing.T) {
	root := ".."
	controlDir := filepath.Join(root, "scripts", "control_windows")

	// Initialize manager to get actual current profiles
	cfgDir := t.TempDir()
	restore := engine.SetConfigDirForTest(cfgDir)
	t.Cleanup(func() {
		providers.CloseLogger()
		restore()
	})
	manager := providers.NewProviderManager()
	assets, _ := engine.ExtractAssets()
	if assets != nil {
		wp := providers.NewZapret2WindowsProvider(assets.BinDir, assets.LuaDir, assets.EngineSHA256, false)
		if wp != nil {
			engine.RegisterWindowsProfileCatalog(wp, assets.LuaDir)
			manager.Register(wp)
		}
	}

	availableProfiles := manager.GetProfiles("Zapret 2 (winws)")

	for launcherName, expectedArg := range windowsLaunchers {
		launcherPath := filepath.Join(controlDir, launcherName)
		contentBytes, err := os.ReadFile(launcherPath)
		if err != nil {
			t.Fatalf("Required launcher %s missing from %s: %v", launcherName, controlDir, err)
		}
		content := string(contentBytes)

		// 1. Must contain elevation check
		if !strings.Contains(content, "net session") {
			t.Errorf("Launcher %s is missing 'net session' elevation check", launcherName)
		}

		// 2. Must reference Unbound.exe
		if !strings.Contains(content, "Unbound.exe") {
			t.Errorf("Launcher %s does not reference Unbound.exe", launcherName)
		}

		// 3. A synchronous launcher must propagate its child failure rather
		// than pause or turn it into a successful cmd.exe exit.
		if !strings.Contains(strings.ToLower(content), "exit /b %errorlevel%") {
			t.Errorf("Launcher %s does not propagate the child exit code", launcherName)
		}
		if strings.Contains(strings.ToLower(content), "pause") {
			t.Errorf("Launcher %s pauses instead of returning a scriptable failure", launcherName)
		}

		// 3. Must reference the expected CLI mode or profile alias
		if !strings.Contains(content, expectedArg) {
			t.Errorf("Launcher %s missing expected argument %q", launcherName, expectedArg)
		}

		// 4. Must NOT reference legacy external winws paths or invalid flags
		if strings.Contains(content, "core_bin\\winws2.exe") || strings.Contains(content, "--driver") {
			t.Errorf("Launcher %s references obsolete or internal winws2 paths", launcherName)
		}

		// 5. If it's a profile launcher, verify the profile alias resolves to an actual profile
		if !strings.HasPrefix(expectedArg, "--") && len(availableProfiles) > 0 {
			resolved := false
			for _, p := range availableProfiles {
				pLower := strings.ToLower(p)
				if strings.Contains(pLower, expectedArg) || (expectedArg == "rec" && strings.Contains(pLower, "recommended")) ||
					(expectedArg == "univ" && strings.Contains(pLower, "universal")) ||
					(expectedArg == "alt1" && strings.Contains(pLower, "alternative 1")) ||
					(expectedArg == "alt2" && strings.Contains(pLower, "alternative 2")) {
					resolved = true
					break
				}
			}
			if !resolved {
				t.Errorf("Launcher %s uses alias %q which does not match any current engine profiles: %v",
					launcherName, expectedArg, availableProfiles)
			}
		}
	}
}

func windowsPublicSources() map[string]string {
	sources := map[string]string{
		"Unbound.exe":            "build/bin/unbound.exe",
		"README.md":              "README.md",
		"README_RELEASE.txt":     "README_RELEASE.txt",
		"CHANGELOG.md":           "CHANGELOG.md",
		"LICENSE":                "LICENSE",
		"ZAPRET2_LICENSE.txt":    "engine/third_party/ZAPRET2_LICENSE.txt",
		"ZAPRET_LICENSE.txt":     "engine/third_party/ZAPRET_LICENSE.txt",
		"GOLUA_LICENSE.txt":      "engine/third_party/GOLUA_LICENSE.txt",
		"ENGINE_PROVENANCE.json": "engine/ENGINE_PROVENANCE.json",
	}
	for name := range windowsLaunchers {
		sources[name] = "scripts/control_windows/" + name
	}
	return sources
}

var windowsQAScripts = []string{
	"windows_bundle_check.ps1",
	"verify_uac_acceptance.ps1", "run_offline_physical_acceptance.ps1",
	"start_offline_physical_acceptance.ps1", "show_offline_acceptance_status.ps1",
	"run_privileged_preflight.ps1", "start_privileged_preflight.ps1",
	"final_acceptance.ps1", "final_acceptance.cmd", "run_published_release_acceptance.ps1",
	"validate-network-without-vpn.ps1",
}

func windowsPackageHash(t *testing.T, file io.ReadCloser) string {
	t.Helper()
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func checkWindowsBundle(t *testing.T, path string, expected map[string]string, version, commit string) {
	t.Helper()
	archive, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()

	const manifest = "BUNDLE_SHA256SUMS.txt"
	const candidate = "CANDIDATE.json"
	actual := make(map[string]string)
	for _, entry := range archive.File {
		name := entry.Name
		_, allowed := expected[name]
		if (!allowed && name != manifest) || actual[name] != "" || !entry.Mode().IsRegular() {
			t.Fatalf("%s: unexpected, duplicate or non-regular payload %q", path, name)
		}
		file, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		actual[name] = windowsPackageHash(t, file)
	}
	for name, want := range expected {
		if got := actual[name]; got == "" || (want != "" && got != want) {
			t.Fatalf("%s: missing or mismatched %s: got %q, want %q", path, name, got, want)
		}
	}

	data, err := fs.ReadFile(archive, manifest)
	if err != nil {
		t.Fatal(err)
	}
	delete(actual, manifest)
	for line := range strings.Lines(string(data)) {
		sum, name, ok := strings.Cut(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"), "  ")
		if !ok || sum == "" || actual[name] != sum {
			t.Fatalf("%s: invalid, duplicate or mismatched manifest entry %q", path, line)
		}
		delete(actual, name)
	}
	if len(actual) != 0 {
		t.Fatalf("%s: payloads not covered by manifest: %v", path, actual)
	}

	data, err = fs.ReadFile(archive, candidate)
	if err != nil {
		t.Fatal(err)
	}
	var metadata struct {
		Version  string               `json:"version"`
		Commit   string               `json:"candidate_commit"`
		ExeHash  string               `json:"exe_sha256"`
		Identity engine.BuildIdentity `json:"identity"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &metadata); err != nil {
		t.Fatal(err)
	}
	id := metadata.Identity
	if metadata.Version != version || metadata.Commit != commit || metadata.ExeHash != expected["Unbound.exe"] ||
		id.Version != version || id.Commit != commit || id.Dirty == nil || *id.Dirty ||
		id.Channel != "release" || id.OS != "windows" || id.Arch != "amd64" {
		t.Fatalf("%s: invalid candidate identity: %s", path, data)
	}
	// The QA bundle must carry the very same candidate metadata as the public one.
	expected[candidate] = fmt.Sprintf("%x", sha256.Sum256(data))
}

func checkWindowsBundlePair(t *testing.T, root, public, qa, version, commit string) {
	t.Helper()
	expected := map[string]string{"CANDIDATE.json": ""}
	addSource := func(name, relative string) {
		file, err := os.Open(filepath.Join(root, relative))
		if err != nil {
			t.Fatal(err)
		}
		expected[name] = windowsPackageHash(t, file)
	}
	for name, relative := range windowsPublicSources() {
		addSource(name, relative)
	}
	checkWindowsBundle(t, public, expected, version, commit)
	for _, name := range windowsQAScripts {
		addSource(name, "scripts/windows/"+name)
	}
	checkWindowsBundle(t, qa, expected, version, commit)
}

func TestWindowsPackagingArchive(t *testing.T) {
	public := os.Getenv("UNBOUND_WINDOWS_ARCHIVE")
	qa := os.Getenv("UNBOUND_WINDOWS_QA_ARCHIVE")
	if public == "" && qa == "" {
		t.Skip("set UNBOUND_WINDOWS_ARCHIVE and UNBOUND_WINDOWS_QA_ARCHIVE to inspect a staged pair")
	}
	commit := os.Getenv("UNBOUND_BUILD_COMMIT")
	if public == "" || qa == "" || commit == "" {
		t.Fatal("both Windows archives and UNBOUND_BUILD_COMMIT are required")
	}
	checkWindowsBundlePair(t, "..", public, qa, engine.Version, commit)
}

// Exercise archive I/O without building or executing Unbound or any packaged script.
func TestWindowsPackagingIsolated(t *testing.T) {
	root := filepath.Join(t.TempDir(), "temporary project")
	const version = "1.2.3"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const base = "release/unbound-v" + version + "-windows-amd64"
	write := func(relative string) {
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture: "+relative), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, relative := range windowsPublicSources() {
		write(relative)
	}
	for _, name := range windowsQAScripts {
		write("scripts/windows/" + name)
	}
	for _, stale := range []string{
		"scripts/control_windows/final_acceptance.cmd", "scripts/control_windows/unknown.cmd",
		"scripts/windows/local.Tests.ps1", base + "/old.ps1", base + "-qa/debug.log",
		base + ".zip", base + "-qa.zip",
	} {
		write(stale)
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `
		$ErrorActionPreference = 'Stop'
		. ../scripts/build/windows_bundle.ps1
		$root = $env:FIXTURE_ROOT
		$identity = [pscustomobject]@{
			version = $env:FIXTURE_VERSION; commit = $env:FIXTURE_COMMIT
			dirty = $false; channel = 'release'; os = 'windows'; arch = 'amd64'
		}
		$hash = (Get-FileHash -LiteralPath (Join-Path $root 'build/bin/unbound.exe') -Algorithm SHA256).Hash.ToLowerInvariant()
		function Build-Pair {
			New-WindowsBundlePair -ProjectRoot $root -Version $identity.version -CandidateCommit $identity.commit -BinaryHash $hash -Identity $identity
		}
		function Must-Reject([scriptblock]$action) {
			try { & $action } catch { return }
			throw "Unexpected acceptance: $action"
		}
		$public, $qa = Build-Pair
		$dest = Join-Path $root 'unpacked public'
		$qaDest = Join-Path $root 'unpacked qa'
		$sha = (Get-FileHash -LiteralPath $public).Hash
		Must-Reject { Expand-VerifiedWindowsBundle $public $dest ('0' * 64) }
		Must-Reject { Expand-VerifiedWindowsBundle $qa $dest (Get-FileHash -LiteralPath $qa).Hash }
		if (Test-Path -LiteralPath $dest) { throw 'Extracted before validation' }
		Expand-VerifiedWindowsBundle $public $dest $sha
		[IO.Compression.ZipFile]::ExtractToDirectory($qa, $qaDest)
		Assert-WindowsBundle $qaDest -QA -Version $identity.version -Commit $identity.commit
		Assert-WindowsBundle $dest -Version $identity.version -Commit $identity.commit
		Must-Reject { Assert-WindowsBundle $dest -Commit ('0' * 40) }
		Must-Reject { Assert-WindowsBundle $dest -QA }
		$manifest = Join-Path $dest 'BUNDLE_SHA256SUMS.txt'
		$lines = [IO.File]::ReadAllLines($manifest)
		foreach ($bad in 'malformed', $lines[0], ($hash + '  ../Unbound.exe')) {
			[IO.File]::WriteAllLines($manifest, [string[]]($lines + $bad))
			Must-Reject { Assert-WindowsBundle $dest }
		}
		[IO.File]::WriteAllLines($manifest, [string[]]$lines[1..($lines.Length-1)])
		Must-Reject { Assert-WindowsBundle $dest }
		[IO.File]::WriteAllLines($manifest, $lines)
		[IO.File]::AppendAllText((Join-Path $dest 'Unbound.exe'), 'tampered')
		Must-Reject { Assert-WindowsBundle $dest }
		$identity.dirty = $true
		Must-Reject { Build-Pair }
		$identity.dirty = $false
		$oldQA = (Get-FileHash -LiteralPath $qa).Hash
		$lock = [IO.File]::OpenRead($public)
		try {
			$identity.commit = '1' * 40
			Must-Reject { Build-Pair }
		} finally { $lock.Dispose() }
		if ((Get-FileHash -LiteralPath $qa).Hash -ne $oldQA -or (Get-FileHash -LiteralPath $public).Hash -ne $sha) {
			throw 'Failed replacement lost the previous package pair'
		}
	`)
	cmd.Env = append(os.Environ(), "FIXTURE_ROOT="+root, "FIXTURE_VERSION="+version, "FIXTURE_COMMIT="+commit)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("package temporary Windows fixtures: %v\n%s", err, output)
	}
	checkWindowsBundlePair(t, root, filepath.Join(root, base+".zip"), filepath.Join(root, base+"-qa.zip"), version, commit)
}

func TestWindowsPackagingArchiveUsesGUISubsystem(t *testing.T) {
	archivePath := os.Getenv("UNBOUND_WINDOWS_ARCHIVE")
	if archivePath == "" {
		t.Skip("set UNBOUND_WINDOWS_ARCHIVE to validate a staged Windows release archive")
	}

	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatalf("open Windows release archive: %v", err)
	}
	defer archive.Close()

	for _, file := range archive.File {
		if file.Name != "Unbound.exe" {
			continue
		}

		contents, err := file.Open()
		if err != nil {
			t.Fatalf("open Unbound.exe in staged archive: %v", err)
		}
		temporaryPath := filepath.Join(t.TempDir(), "Unbound.exe")
		temporaryExecutable, err := os.Create(temporaryPath)
		if err != nil {
			contents.Close()
			t.Fatalf("create temporary Unbound.exe: %v", err)
		}
		if _, err := io.Copy(temporaryExecutable, contents); err != nil {
			temporaryExecutable.Close()
			contents.Close()
			t.Fatalf("extract temporary Unbound.exe: %v", err)
		}
		if err := temporaryExecutable.Close(); err != nil {
			contents.Close()
			t.Fatalf("close temporary Unbound.exe: %v", err)
		}
		if err := contents.Close(); err != nil {
			t.Fatalf("close Unbound.exe in staged archive: %v", err)
		}
		executable, err := pe.Open(temporaryPath)
		if err != nil {
			t.Fatalf("parse Unbound.exe PE headers: %v", err)
		}
		if executable.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
			executable.Close()
			t.Fatalf("Unbound.exe PE machine = %#x, want AMD64", executable.Machine)
		}
		if executable.OptionalHeader == nil {
			executable.Close()
			t.Fatal("Unbound.exe has no PE optional header")
		}
		var subsystem uint16
		switch header := executable.OptionalHeader.(type) {
		case *pe.OptionalHeader32:
			subsystem = header.Subsystem
		case *pe.OptionalHeader64:
			subsystem = header.Subsystem
		default:
			executable.Close()
			t.Fatalf("Unbound.exe has unexpected optional header type %T", executable.OptionalHeader)
		}
		if err := executable.Close(); err != nil {
			t.Fatalf("close Unbound.exe PE reader: %v", err)
		}
		if subsystem != pe.IMAGE_SUBSYSTEM_WINDOWS_GUI {
			t.Fatalf("Unbound.exe PE subsystem = %d, want Windows GUI (%d)", subsystem, pe.IMAGE_SUBSYSTEM_WINDOWS_GUI)
		}
		return
	}
	t.Fatal("staged Windows archive has no Unbound.exe")
}
