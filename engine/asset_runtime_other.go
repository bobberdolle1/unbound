//go:build !windows

package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

func publishNewAsset(staged, destination string) error {
	return os.Link(staged, destination)
}

func prepareAssetRuntime() (*assetRuntimeWorkspace, error) {
	baseDir := os.TempDir()
	cleanupStaleUnixRuntimes(baseDir)
	dir, err := os.MkdirTemp(baseDir, fmt.Sprintf("unbound-runtime-%d-", os.Getpid()))
	if err != nil {
		return nil, fmt.Errorf("create private runtime directory: %w", err)
	}
	mode := os.FileMode(0700)
	if runtime.GOOS == "linux" {
		mode = 0711
	}
	if err := os.Chmod(dir, mode); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("prepare traversable runtime directory: %w", err)
	}
	return &assetRuntimeWorkspace{
		stagingDir: dir,
		finalDir:   dir,
		commit:     func() error { return nil },
		cleanup:    func() { _ = os.RemoveAll(dir) },
	}, nil
}

func cleanupStaleUnixRuntimes(baseDir string) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "unbound-runtime-") {
			continue
		}
		pidText := strings.SplitN(strings.TrimPrefix(entry.Name(), "unbound-runtime-"), "-", 2)[0]
		pid, err := strconv.Atoi(pidText)
		if err != nil || unixProcessAlive(pid) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(baseDir, entry.Name()))
	}
}

func unixProcessAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}
