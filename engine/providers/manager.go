// Package providers manages engine implementations for packet bypass across OSes.
package providers

import (
	"context"
	"fmt"
	"sync"
	"time"

	"unbound/engine/customlua"
)

type ProviderManager struct {
	providers      map[string]BypassProvider
	activeProvider BypassProvider
	restartProfile string
	startedAt      time.Time
	mu             sync.Mutex
}

func NewProviderManager() *ProviderManager {
	return &ProviderManager{
		providers: make(map[string]BypassProvider),
	}
}

func (m *ProviderManager) Register(p BypassProvider) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.providers[p.Name()] = p
}

func (m *ProviderManager) GetEngineNames() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for name := range m.providers {
		names = append(names, name)
	}
	return names
}

func (m *ProviderManager) GetProfiles(engineName string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.providers[engineName]; ok {
		return p.GetProfiles()
	}
	return []string{}
}

func (m *ProviderManager) Start(ctx context.Context, engineName string, profileName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	p, ok := m.providers[engineName]
	if !ok {
		availableEngines := []string{}
		for name := range m.providers {
			availableEngines = append(availableEngines, name)
		}
		return fmt.Errorf("engine not found: %s (available: %v)", engineName, availableEngines)
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	// An error state may still own a child. Never lose that handle on a failed switch.
	if m.activeProvider != nil && m.activeProvider.GetStatus() != StatusStopped {
		if profileName == customlua.Profile {
			if _, err := customlua.LoadValidated(); err != nil {
				return err
			}
		}
		if err := m.stopLocked(); err != nil {
			return fmt.Errorf("stop %s before switching profiles: %w", m.activeProvider.Name(), err)
		}
	}
	m.activeProvider = p
	m.restartProfile = ""
	m.startedAt = time.Time{}
	if err := p.Start(ctx, profileName); err != nil {
		return err
	}
	m.startedAt = time.Now()
	m.restartProfile = profileName
	return nil
}

// RestartExited consumes one recovery attempt for a successful explicit Start.
// A provider may be in Error while still owning a process (e.g. stop timeout).
// Only its reaper clearing the profile makes an unexpected exit recoverable.
func (m *ProviderManager) RestartExited(ctx context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.activeProvider.(BypassProviderWithCallbacks)
	if !ok || m.restartProfile == "" || ctx.Err() != nil {
		return false, nil
	}
	status := p.GetStatus()
	if (status != StatusStopped && status != StatusError) || p.CurrentProfile() != "" {
		return false, nil
	}
	profile := m.restartProfile
	m.restartProfile = ""
	m.startedAt = time.Time{}
	if err := p.Start(ctx, profile); err != nil {
		return false, err
	}
	if p.GetStatus() != StatusRunning || p.CurrentProfile() != profile {
		return false, fmt.Errorf("restart of %q did not reach running state", profile)
	}
	m.startedAt = time.Now()
	return true, nil
}

func (m *ProviderManager) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopLocked()
}

func (m *ProviderManager) stopLocked() error {
	// A user stop revokes recovery even if the child exits after a timeout.
	m.restartProfile = ""
	if m.activeProvider == nil {
		return nil
	}
	if err := m.activeProvider.Stop(); err != nil {
		return err
	}
	if state := m.activeProvider.GetStatus(); state != StatusStopped {
		return fmt.Errorf("%s did not confirm shutdown: %s", m.activeProvider.Name(), state)
	}
	m.startedAt = time.Time{}
	return nil
}

func (m *ProviderManager) GetStatus() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeProvider != nil {
		return m.activeProvider.GetStatus()
	}
	return StatusStopped
}

func (m *ProviderManager) GetLogs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeProvider != nil {
		return m.activeProvider.GetLogs()
	}
	return []string{"No engine selected."}
}

func (m *ProviderManager) CheckPrivileges() (bool, error) {
	// Assume all providers require the same privileges, just check the first one
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.providers {
		return p.CheckPrivileges()
	}
	return false, fmt.Errorf("no providers registered")
}
func (m *ProviderManager) GetUptime() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.startedAt.IsZero() {
		return time.Since(m.startedAt)
	}
	return 0
}

// CurrentProfileName returns the currently active profile name for the given engine.
// When engineName is empty, it delegates to the active provider (matching ActiveProfileName).
// Returns empty string if no profile is active or engine not found.
func (m *ProviderManager) CurrentProfileName(engineName string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeProvider == nil {
		return ""
	}
	if engineName == "" {
		if bp, ok := m.activeProvider.(BypassProviderWithCallbacks); ok {
			return bp.CurrentProfile()
		}
		return ""
	}
	if p, ok := m.providers[engineName]; ok && p == m.activeProvider {
		if bp, ok := p.(BypassProviderWithCallbacks); ok {
			return bp.CurrentProfile()
		}
	}
	return ""
}

// ActiveProfileName returns the currently active profile name across any active engine.
func (m *ProviderManager) ActiveProfileName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeProvider == nil {
		return ""
	}
	if bp, ok := m.activeProvider.(BypassProviderWithCallbacks); ok {
		return bp.CurrentProfile()
	}
	return ""
}

// ActiveEngineName returns the name of the currently active engine.
func (m *ProviderManager) ActiveEngineName() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeProvider != nil {
		return m.activeProvider.Name()
	}
	return ""
}

func (m *ProviderManager) GetStatusInfo() map[string]interface{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := StatusStopped
	engineName := ""
	if m.activeProvider != nil {
		status = m.activeProvider.GetStatus()
		engineName = m.activeProvider.Name()
	}
	var uptimeSec int64
	if !m.startedAt.IsZero() {
		uptimeSec = int64(time.Since(m.startedAt).Seconds())
	}
	return map[string]interface{}{
		"status":         string(status),
		"engine":         engineName,
		"uptime_seconds": uptimeSec,
	}
}

// RegisterProfile dynamically registers a strategy into an engine provider.
func (m *ProviderManager) RegisterProfile(engineName, profileName string, args []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.providers[engineName]; ok {
		if r, ok := p.(interface{ RegisterProfile(string, []string) }); ok {
			r.RegisterProfile(profileName, args)
		}
	} else if m.activeProvider != nil {
		if r, ok := m.activeProvider.(interface{ RegisterProfile(string, []string) }); ok {
			r.RegisterProfile(profileName, args)
		}
	} else {
		for _, p := range m.providers {
			if r, ok := p.(interface{ RegisterProfile(string, []string) }); ok {
				r.RegisterProfile(profileName, args)
			}
		}
	}
}
