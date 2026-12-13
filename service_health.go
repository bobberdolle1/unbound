package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"
	"time"

	"unbound/engine"
	"unbound/engine/providers"
)

const serviceHealthTTL = 40 * time.Second

type serviceHealth struct {
	status        string
	checkedAt     time.Time
	services      map[string]int64
	serviceStatus map[string]string
	uncertain     bool
}

type serviceMonitor struct {
	poll          sync.Mutex // serialize concurrent Wails requests, not tray reads
	mu            sync.Mutex
	last          serviceHealth
	cancel        context.CancelFunc
	generation    uint64
	toolsChecked  time.Time
	toolsDetected bool
}

func (m *serviceMonitor) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
	}
	m.generation++
	m.last = serviceHealth{}
}

func (a *App) providerStatusChanged(status providers.Status) {
	a.health.reset()
	appRuntimeEventsEmit(a.ctx, "status_changed", status)
	a.TriggerTrayUpdate()
}

func (a *App) cachedServiceText() string {
	a.health.mu.Lock()
	snapshot := a.health.last
	a.health.mu.Unlock()
	if snapshot.checkedAt.IsZero() {
		return "TLS: нет данных"
	}
	if time.Since(snapshot.checkedAt) >= serviceHealthTTL {
		return "TLS: данные устарели"
	}
	label := fmt.Sprintf("TLS: %d/%d", len(snapshot.services), len(snapshot.serviceStatus))
	if snapshot.uncertain {
		label += " · маршрут не подтверждён"
	}
	return label
}

func summarizeServiceHealth(results []engine.ProbeResult) serviceHealth {
	s := serviceHealth{status: "failed", checkedAt: time.Now(), services: make(map[string]int64), serviceStatus: make(map[string]string)}
	for _, result := range results {
		if result.Status == engine.StatusPass {
			s.services[result.Name] = result.Latency.Milliseconds()
			s.serviceStatus[result.Name] = "ok"
		} else {
			class := result.Class
			if class == "" {
				class = engine.FailUnknown
			}
			s.serviceStatus[result.Name] = string(class)
		}
	}
	switch {
	case len(results) == 0:
		return serviceHealth{status: "error"}
	case len(s.services) == len(results):
		s.status = "ok"
	case len(s.services) > 0:
		s.status = "partial"
	}
	return s
}

func probeServices(ctx context.Context) []engine.ProbeResult {
	targets := [...]struct{ name, url string }{
		{"YouTube", "https://www.youtube.com"},
		{"Discord", "https://discord.com"},
		{"Instagram", "https://www.instagram.com"},
	}
	ce := engine.NewConnectivityEngine(4 * time.Second)
	results := make([]engine.ProbeResult, len(targets))
	var wg sync.WaitGroup
	for i, target := range targets {
		wg.Go(func() {
			results[i] = ce.ProbeTLS(ctx, target.url)
			results[i].Name = target.name
		})
	}
	wg.Wait()
	return results
}

// ProbeTLS measures the current TCP route, not application traffic through
// system proxies. A process name or proxy variable is only an uncertainty hint.
func (a *App) routeUncertain() bool {
	a.health.mu.Lock()
	checked, detected := a.health.toolsChecked, a.health.toolsDetected
	a.health.mu.Unlock()
	if runtime.GOOS == "windows" && time.Since(checked) >= time.Minute {
		detected = len(a.CheckConflicts()) != 0
	}
	if detected || runtime.GOOS == "darwin" || checked.IsZero() && runtime.GOOS != "windows" {
		return true
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "HTTP_PROXY", "http_proxy"} {
		if os.Getenv(key) != "" {
			return true
		}
	}
	return false
}

func (a *App) serviceProbeState() string {
	a.mu.Lock()
	paused := a.closing || a.profileChange || a.autoTuneCancel != nil
	svc := a.vNextService
	a.mu.Unlock()
	a.doctorMu.Lock()
	paused = paused || a.doctorCancel != nil
	a.doctorMu.Unlock()
	if paused || engine.GetCoordinator().IsBusy() {
		return "paused"
	}
	if svc != nil {
		status := svc.Status()
		if status.State == "STATE_RESTORE_FAILED" {
			return "paused"
		}
		if status.Active {
			return "managed"
		}
	}
	if a.manager.GetStatus() == providers.StatusRunning {
		return "running"
	}
	return "stopped"
}

func (a *App) measureServices(probe func(context.Context) []engine.ProbeResult, uncertain func() bool) serviceHealth {
	m := &a.health
	m.poll.Lock()
	defer m.poll.Unlock()
	state := a.serviceProbeState()
	if state == "stopped" || state == "paused" {
		m.reset()
		return serviceHealth{status: state}
	}
	m.mu.Lock()
	if time.Since(m.last.checkedAt) < 10*time.Second {
		snapshot := m.last
		m.mu.Unlock()
		return snapshot
	}
	generation := m.generation
	ctx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
	m.cancel = cancel
	m.mu.Unlock()
	defer cancel()

	snapshot := summarizeServiceHealth(probe(ctx))
	if ctx.Err() != context.Canceled {
		snapshot.uncertain = uncertain()
	}
	current := a.serviceProbeState()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancel = nil
	if current != state || m.generation != generation || ctx.Err() == context.Canceled {
		m.last = serviceHealth{}
		return serviceHealth{status: "paused"}
	}
	m.last = snapshot
	a.TriggerTrayUpdate()
	return snapshot
}

// GetLivePing is the Wails polling endpoint. Only per-service TLS timings are
// meaningful: a single fast host says nothing about the remaining targets.
func (a *App) GetLivePing() map[string]interface{} {
	s := a.measureServices(probeServices, a.routeUncertain)
	var checkedAt int64
	if !s.checkedAt.IsZero() {
		checkedAt = s.checkedAt.UnixMilli()
	}
	return map[string]interface{}{
		"active": checkedAt != 0, "status": s.status, "checkedAt": checkedAt,
		"services": s.services, "serviceStatus": s.serviceStatus, "uncertain": s.uncertain,
	}
}
