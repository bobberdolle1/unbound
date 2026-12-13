package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DiscordCacheCleanupResult provides a complete, honest audit of the cache clearing operation.
type DiscordCacheCleanupResult struct {
	InstallationsFound []string `json:"installationsFound"`
	PathsScanned       []string `json:"pathsScanned"`
	PathsRemoved       []string `json:"pathsRemoved"`
	FilesRemoved       int      `json:"filesRemoved"`
	BytesBefore        int64    `json:"bytesBefore"`
	BytesAfter         int64    `json:"bytesAfter"`
	BytesFreed         int64    `json:"bytesFreed"`
	Failures           []string `json:"failures"`
	DiscordRunning     bool     `json:"discordRunning"`
	RunningProcesses   []string `json:"runningProcesses,omitempty"`
	Status             string   `json:"status"` // SUCCESS, PARTIAL, NO_CACHE_FOUND, RUNNING, FAILED
	Message            string   `json:"message"`
}

var safeCacheSubdirs = []string{
	"Cache",
	"Code Cache",
	"GPUCache",
	"DawnCache",
	"DnsCache",
}

// Request a graceful close only for the clients the user agreed to close.
// Never force-kill a process tree or proceed if a client is still running.
func requestDiscordClose(processes []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	for _, name := range processes {
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(ctx, "taskkill.exe", "/IM", name)
			cmd.SysProcAttr = GetHiddenSysProcAttr()
		} else {
			cmd = exec.CommandContext(ctx, "pkill", "-TERM", "-x", name)
		}
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	for {
		running, err := discordProcesses()
		if err != nil || len(running) == 0 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// isPathWithinSafeDiscordBoundary validates that the candidate deletion path strictly
// resides inside an authorized Discord user data root and matches a permitted cache directory.
func isPathWithinSafeDiscordBoundary(candidatePath string, knownRoots map[string]string) bool {
	if candidatePath == "" {
		return false
	}

	cleanPath := filepath.Clean(candidatePath)
	absPath, err := filepath.Abs(cleanPath)
	if err != nil {
		return false
	}

	base := filepath.Base(absPath)
	parent := filepath.Clean(filepath.Dir(absPath))

	// Verify base is strictly in safe cache allowlist
	isAllowedBase := false
	for _, safe := range safeCacheSubdirs {
		if strings.EqualFold(base, safe) {
			isAllowedBase = true
			break
		}
	}
	if !isAllowedBase {
		return false
	}

	// Verify parent is strictly one of the known Discord root directories
	isAllowedParent := false
	for _, root := range knownRoots {
		cleanRoot := filepath.Clean(root)
		absRoot, err := filepath.Abs(cleanRoot)
		if err == nil && strings.EqualFold(parent, absRoot) {
			isAllowedParent = true
			break
		}
	}
	if !isAllowedParent {
		return false
	}

	// Never delete root, root parent, or drive root
	if absPath == parent || filepath.Dir(parent) == parent {
		return false
	}

	// A symlink in the application root could redirect Cache to another app.
	for _, dir := range []string{parent, absPath} {
		info, err := os.Lstat(dir)
		if err != nil && !os.IsNotExist(err) {
			return false
		}
		if err == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
			return false
		}
	}
	return true
}

// ClearDiscordCacheStructured cleans Discord cache without closing processes.
func ClearDiscordCacheStructured() *DiscordCacheCleanupResult {
	return ClearDiscordCacheWithOptions(false)
}

// ClearDiscordCacheWithOptions executes Discord cache cleanup, optionally terminating
// Discord processes upon user consent to ensure complete, unlocked deletion.
func ClearDiscordCacheWithOptions(closeIfRunning bool) *DiscordCacheCleanupResult {
	logger := GetLogger()
	result := &DiscordCacheCleanupResult{
		InstallationsFound: make([]string, 0, 3),
		PathsScanned:       make([]string, 0, 15),
		PathsRemoved:       make([]string, 0, 15),
		Failures:           make([]string, 0),
	}

	procs, err := discordProcesses()
	result.RunningProcesses = procs
	result.DiscordRunning = len(procs) > 0
	if err == nil && result.DiscordRunning && !closeIfRunning {
		result.Status = "RUNNING"
		result.Message = "Сначала закройте Discord и повторите очистку."
		return result
	}
	if err == nil && result.DiscordRunning {
		err = requestDiscordClose(procs)
		result.DiscordRunning = err != nil
	}
	if err != nil {
		result.Status = "FAILED"
		result.Message = "Не удалось подтвердить, что Discord закрыт. Кэш не изменён."
		result.Failures = append(result.Failures, err.Error())
		return result
	}

	// 2. Discover Discord installation roots
	roots := getDiscordInstallationRoots()

	var existingCacheDirs []string
	for flavor, rootDir := range roots {
		if stat, err := os.Stat(rootDir); err == nil && stat.IsDir() {
			result.InstallationsFound = append(result.InstallationsFound, flavor)
			for _, sub := range safeCacheSubdirs {
				cachePath := filepath.Join(rootDir, sub)
				result.PathsScanned = append(result.PathsScanned, cachePath)
				if cStat, err := os.Stat(cachePath); err == nil && cStat.IsDir() {
					existingCacheDirs = append(existingCacheDirs, cachePath)
				}
			}
		}
	}

	if len(existingCacheDirs) == 0 {
		result.Status = "NO_CACHE_FOUND"
		result.Message = "Файлы кэша Discord не обнаружены (кэш уже чист)."
		return result
	}

	// 3. Measure bytes before deletion
	var totalBefore int64
	var fileCount int
	for _, dir := range existingCacheDirs {
		bytes, files := computeDirSize(dir)
		totalBefore += bytes
		fileCount += files
	}
	result.BytesBefore = totalBefore

	// 4. Perform safe removal with strict filesystem boundary checks
	for _, dir := range existingCacheDirs {
		if !isPathWithinSafeDiscordBoundary(dir, roots) {
			logger.Errorf("Cache", "[CACHE][SECURITY] rejected unsafe deletion target: %s", dir)
			result.Failures = append(result.Failures, fmt.Sprintf("%s: rejected by safety boundary", filepath.Base(dir)))
			continue
		}

		logger.Infof("Cache", "[CACHE] removing safe cache directory: %s", dir)
		err := os.RemoveAll(dir)
		if err != nil {
			logger.Warnf("Cache", "[CACHE] remove failed for %s: %v", dir, err)
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", filepath.Base(filepath.Dir(dir))+"/"+filepath.Base(dir), err))
		} else {
			result.PathsRemoved = append(result.PathsRemoved, dir)
		}
	}

	// 5. Measure bytes after deletion to confirm real freed space
	var totalAfter int64
	for _, dir := range existingCacheDirs {
		if stat, err := os.Stat(dir); err == nil && stat.IsDir() {
			bytes, remaining := computeDirSize(dir)
			totalAfter += bytes
			fileCount -= remaining
		}
	}
	result.BytesAfter = totalAfter
	result.BytesFreed = totalBefore - totalAfter
	if result.BytesFreed < 0 {
		result.BytesFreed = 0
	}
	result.FilesRemoved = max(0, fileCount)

	// 6. Compute status and human-readable message
	freedStr := formatBytes(result.BytesFreed)

	if len(result.Failures) == 0 {
		result.Status = "SUCCESS"
		result.Message = fmt.Sprintf("Кэш Discord успешно очищен. Освобождено %s.", freedStr)
	} else if result.BytesFreed > 0 {
		result.Status = "PARTIAL"
		result.Message = fmt.Sprintf("Кэш очищен частично (%s освобождено; %d папок заблокировано).", freedStr, len(result.Failures))
	} else {
		result.Status = "FAILED"
		result.Message = fmt.Sprintf("Не удалось очистить кэш Discord (%d ошибок доступа).", len(result.Failures))
	}

	return result
}

func getDiscordInstallationRoots() map[string]string {
	roots := make(map[string]string)

	switch runtime.GOOS {
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData != "" {
			roots["Discord Stable"] = filepath.Join(appData, "discord")
			roots["Discord PTB"] = filepath.Join(appData, "discordptb")
			roots["Discord Canary"] = filepath.Join(appData, "discordcanary")
		}
	case "darwin":
		home, err := os.UserHomeDir()
		if err == nil {
			appSupport := filepath.Join(home, "Library", "Application Support")
			roots["Discord Stable"] = filepath.Join(appSupport, "discord")
			roots["Discord PTB"] = filepath.Join(appSupport, "discordptb")
			roots["Discord Canary"] = filepath.Join(appSupport, "discordcanary")
		}
	default:
		home, err := os.UserHomeDir()
		if err == nil {
			configDir := filepath.Join(home, ".config")
			roots["Discord Stable"] = filepath.Join(configDir, "discord")
			roots["Discord PTB"] = filepath.Join(configDir, "discordptb")
			roots["Discord Canary"] = filepath.Join(configDir, "discordcanary")
		}
	}
	return roots
}

var discordProcesses = func() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "tasklist.exe", "/NH")
		cmd.SysProcAttr = GetHiddenSysProcAttr()
	} else {
		cmd = exec.CommandContext(ctx, "ps", "-A", "-o", "comm=")
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("empty process list")
	}
	seen := map[string]bool{}
	var procs []string
	for line := range strings.SplitSeq(string(out), "\n") {
		name := filepath.Base(strings.TrimSpace(line))
		if runtime.GOOS == "windows" {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			name = fields[0]
		}
		switch strings.ToLower(name) {
		case "discord.exe", "discordptb.exe", "discordcanary.exe", "discord", "discordptb", "discordcanary":
			if !seen[name] {
				procs = append(procs, name)
				seen[name] = true
			}
		}
	}
	return procs, nil
}

func computeDirSize(dir string) (int64, int) {
	var totalBytes int64
	var fileCount int

	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			fileCount++
			if info, err := d.Info(); err == nil {
				totalBytes += info.Size()
			}
		}
		return nil
	})

	return totalBytes, fileCount
}

func formatBytes(bytes int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)

	switch {
	case bytes >= gb:
		return fmt.Sprintf("%.2f ГБ", float64(bytes)/float64(gb))
	case bytes >= mb:
		return fmt.Sprintf("%.1f МБ", float64(bytes)/float64(mb))
	case bytes >= kb:
		return fmt.Sprintf("%d КБ", bytes/kb)
	default:
		return fmt.Sprintf("%d байт", bytes)
	}
}
