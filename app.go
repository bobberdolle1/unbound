package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"unbound/engine"
	"unbound/engine/autotunevnext"
	"unbound/engine/customlua"
	"unbound/engine/providers"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type App struct {
	ctx                 context.Context
	manager             *providers.ProviderManager
	assets              *engine.AssetPaths
	newVNextService     func(*providers.ProviderManager, *engine.AssetPaths) *productVNextService
	vNextService        *productVNextService
	startMinimized      bool
	debugMode           bool
	autoTuneCancel      context.CancelFunc
	vNextCancel         context.CancelFunc
	autoTuneWG          sync.WaitGroup
	autoReconnectCancel context.CancelFunc
	autoReconnectWG     sync.WaitGroup
	startupCancel       context.CancelFunc
	startupWG           sync.WaitGroup
	managedHealthCancel context.CancelFunc
	managedHealthWG     sync.WaitGroup
	autoReconnectID     uint64
	profileChangeMu     sync.Mutex
	settingsMu          sync.Mutex
	profileChange       bool
	mu                  sync.Mutex
	closing             bool
	quitting            bool

	// Tray lifecycle & cache
	trayCtx           context.Context
	trayCancel        context.CancelFunc
	trayStarted       bool
	trayUpdateTrigger chan struct{}
	health            serviceMonitor

	// Doctor lifecycle & cancellation
	doctorMu     sync.Mutex
	doctorCancel context.CancelFunc
	doctorRunID  string
	doctorState  *engine.DoctorRunState
}

const (
	vNextShutdownFailsafeMargin = 5 * time.Second
)

var vNextShutdownFailsafeDelay = autotunevnext.DefaultPolicy().MaxDuration + autotunevnext.ManagedCleanupTimeout + vNextShutdownFailsafeMargin

func safeWailsEventsEmit(ctx context.Context, eventName string, optionalData ...interface{}) {
	if ctx != nil && ctx.Value("events") != nil {
		wailsruntime.EventsEmit(ctx, eventName, optionalData...)
	}
}

func safeWailsLogError(ctx context.Context, message string) {
	if ctx != nil && ctx.Value("logger") != nil {
		wailsruntime.LogError(ctx, message)
	}
}

func safeWailsLogErrorf(ctx context.Context, format string, args ...interface{}) {
	if ctx != nil && ctx.Value("logger") != nil {
		wailsruntime.LogErrorf(ctx, format, args...)
	}
}

func safeWailsLogInfo(ctx context.Context, message string) {
	if ctx != nil && ctx.Value("logger") != nil {
		wailsruntime.LogInfo(ctx, message)
	}
}

func safeWailsLogInfof(ctx context.Context, format string, args ...interface{}) {
	if ctx != nil && ctx.Value("logger") != nil {
		wailsruntime.LogInfof(ctx, format, args...)
	}
}

func safeWailsQuit(ctx context.Context) {
	if ctx != nil && ctx.Value("frontend") != nil {
		wailsruntime.Quit(ctx)
	}
}

var (
	appCheckAdminPrivileges     = checkAdminPrivileges
	appRuntimeEventsEmit        = safeWailsEventsEmit
	appRuntimeLogError          = safeWailsLogError
	appRuntimeLogErrorf         = safeWailsLogErrorf
	appRuntimeLogInfo           = safeWailsLogInfo
	appRuntimeLogInfof          = safeWailsLogInfof
	appRuntimeQuit              = safeWailsQuit
	appScheduleShutdownFailsafe = time.AfterFunc
	appForceProcessExit         = os.Exit
	appSetSecureDNS             = setSecureDNSImpl
	appApplyAutoStart           = engine.ApplyAutoStartSetting
	appEnableTimestamps         = engine.EnableTCPTimestamps
)

func NewApp() *App {
	return &App{
		manager:           providers.NewProviderManager(),
		newVNextService:   newProductVNextService,
		trayUpdateTrigger: make(chan struct{}, 1),
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	logger := engine.GetLogger()
	notifMgr := engine.GetNotificationManager()

	// Initialize notification manager with Wails event emitter
	notifMgr.Initialize(ctx, wailsruntime.EventsEmit)

	logger.Info("App", "UNBOUND starting up...")

	// Extract assets
	assets, err := engine.ExtractAssets()
	if err != nil {
		logger.Errorf("App", "Failed to extract assets: %v", err)
		notifMgr.Error("Ошибка запуска", "Не удалось извлечь необходимые файлы")
		wailsruntime.LogErrorf(ctx, "Failed to extract assets: %v", err)
		return
	}
	logger.Info("App", "Assets extracted successfully")

	// Validate startup requirements
	validator := engine.NewStartupValidator(assets)
	validationResult := validator.ValidateStartup()

	if !validationResult.Valid {
		logger.Error("App", "Startup validation failed")
		for _, err := range validationResult.Errors {
			logger.Errorf("App", "Validation error: %s", err)
		}
		notifMgr.Error("Ошибка запуска", "Критические файлы отсутствуют. Переустановите приложение.")
		wailsruntime.LogError(ctx, "Startup validation failed - see logs for details")
		return
	}

	// Log warnings if any
	for _, warning := range validationResult.Warnings {
		logger.Warnf("App", "Validation warning: %s", warning)
	}

	if len(validationResult.Warnings) > 0 {
		notifMgr.Warning("Предупреждение", "Некоторые необязательные компоненты отсутствуют")
	}

	logger.Info("App", "Startup validation passed")
	a.mu.Lock()
	a.assets = assets
	a.mu.Unlock()

	// DNS is a persistent, explicit system change. Do not silently override
	// a later user/VPN change, including after an interrupted restoration.
	settings, settingsErr := engine.GetSettings()
	if settingsErr != nil {
		settings = nil
		logger.Warnf("App", "Не удалось прочитать настройки: %v", settingsErr)
	} else {
		if settings.EnableTCPTimestamps && runtime.GOOS != "darwin" {
			if err := appEnableTimestamps(); err != nil {
				logger.Warnf("App", "TCP timestamps: %v", err)
				notifMgr.Warning("TCP timestamps", "Не удалось применить системную настройку")
			}
		}
		if settings.DiscordCacheAutoClean {
			if result := engine.ClearDiscordCacheWithOptions(false); result.Status == "FAILED" || result.Status == "PARTIAL" {
				logger.Warnf("App", "Очистка кэша Discord: %s", result.Message)
			}
		}
		if path, err := dnsPath(); err == nil {
			j, loadErr := loadDNS(path)
			if loadErr != nil || (j != nil) != settings.SecureDNS || (j != nil && !j.Complete) {
				notifMgr.Warning("Системный DNS", "Проверьте восстановление DNS в настройках. Автоматические изменения не выполнялись.")
			}
		}
	}

	// Self-heal autostart registration if executable path changed (e.g. portable app unpacked in a new folder)
	if healed, healErr := engine.SelfHealAutoStart(); healErr != nil {
		logger.Warnf("Startup", "Autostart self-healing check: %v", healErr)
	} else if healed {
		logger.Info("Startup", "Autostart registration was automatically repaired to current executable")
	}

	// Register OS-specific providers
	registerOSProviders(a, assets)

	// Log registered engines and notify frontend
	engines := a.manager.GetEngineNames()
	logger.Infof("App", "Registered engines: %v", engines)

	// Persisted managed intent has deterministic precedence over legacy
	// AutoStartProfile. They are separate ownership models and never race.
	_, managedIntentPresent, managedIntentErr := loadVNextManagedState()
	_, graphIntentPresent, graphIntentErr := loadVNextGraphState()
	if managedIntentPresent || graphIntentPresent {
		a.startManagedVNextRevalidation(ctx)
	} else if settings != nil && settings.AutoStartProfile {
		a.startLegacyProfileStartup(ctx, settings, engines)
	} else if managedIntentErr != nil || graphIntentErr != nil {
		engine.GetLogger().Warnf("AutoTuneVNext", "managed intent ignored: single=%v graph=%v", managedIntentErr, graphIntentErr)
	}

	a.setupTray()

	if a.startMinimized {
		logger.Info("App", "Starting hidden to tray (--tray); window stays hidden until restored")
	}

	logger.Info("App", "UNBOUND initialized successfully")
	safeWailsLogInfo(ctx, "UNBOUND initialized")
}

func hasPersistedVNextIntent() bool {
	_, singlePresent, singleErr := loadVNextManagedState()
	_, graphPresent, graphErr := loadVNextGraphState()
	if singleErr != nil || graphErr != nil {
		return false
	}
	return singlePresent || graphPresent
}

func (a *App) startManagedVNextRevalidation(parent context.Context) {
	if !hasPersistedVNextIntent() {
		return
	}
	a.mu.Lock()
	if a.closing || a.assets == nil {
		a.mu.Unlock()
		return
	}
	service := a.vNextService
	if service == nil {
		factory := a.newVNextService
		if factory == nil {
			factory = newProductVNextService
		}
		service = factory(a.manager, a.assets)
		a.vNextService = service
	}
	ctx, cancel := context.WithCancel(parent)
	a.startupCancel = cancel
	a.startupWG.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.startupWG.Done()
		defer cancel()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		a.profileChangeMu.Lock()
		defer a.profileChangeMu.Unlock()
		if ctx.Err() != nil {
			return
		}
		status := service.RevalidateSaved(ctx)
		engine.GetLogger().Infof("AutoTuneVNext", "startup revalidation state=%s", status.State)
		if status.Active {
			a.startManagedVNextHealthMonitor(parent, service)
		}
		a.TriggerTrayUpdate()
	}()
}

// startLegacyProfileStartup retains legacy AutoStartProfile behavior only when
// no persisted vNext intent owns startup.
func (a *App) startLegacyProfileStartup(parent context.Context, settings *engine.Settings, engines []string) {
	ctx, cancel := context.WithCancel(parent)
	a.mu.Lock()
	a.startupCancel = cancel
	a.startupWG.Add(1)
	a.mu.Unlock()
	go func() {
		startupDone := false
		defer func() {
			if !startupDone {
				a.startupWG.Done()
			}
		}()
		defer cancel()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if strings.EqualFold(strings.TrimSpace(settings.StartupProfileMode), "autotune") || strings.TrimSpace(settings.StartupProfileMode) == "Автоподбор" {
			a.startupWG.Done()
			startupDone = true
			_ = a.AutoTune()
			return
		}
		if len(engines) == 0 {
			return
		}
		profile := settings.DefaultProfile
		if contains(a.manager.GetProfiles(engines[0]), settings.StartupProfileMode) {
			profile = settings.StartupProfileMode
		}
		if !contains(a.manager.GetProfiles(engines[0]), profile) {
			profiles := a.manager.GetProfiles(engines[0])
			if len(profiles) == 0 {
				return
			}
			profile = profiles[0]
		}
		a.profileChangeMu.Lock()
		defer a.profileChangeMu.Unlock()
		if ctx.Err() == nil {
			if err := a.manager.Start(ctx, engines[0], profile); err == nil {
				_ = engine.SaveLastProfile(profile)
				a.resumeAutoReconnect()
			}
		}
	}()
}

const (
	managedHealthInterval      = 30 * time.Second
	managedHealthFailureLimit  = 2
	managedHealthRecoveryLimit = 2
)

// startManagedVNextHealthMonitor observes the retained exact edge for the
// lifetime of a successfully applied candidate. Recovery attempts are bounded;
// after that bound, it suspends the candidate rather than leaving it active
// without monitoring.
func (a *App) startManagedVNextHealthMonitor(parent context.Context, service *productVNextService) {
	a.mu.Lock()
	if a.closing {
		a.mu.Unlock()
		return
	}
	if a.managedHealthCancel != nil {
		a.managedHealthCancel()
	}
	ctx, cancel := context.WithCancel(parent)
	a.managedHealthCancel = cancel
	a.managedHealthWG.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.managedHealthWG.Done()
		defer cancel()
		ticker := time.NewTicker(managedHealthInterval)
		defer ticker.Stop()
		failures, recoveries := 0, 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			a.profileChangeMu.Lock()
			if ctx.Err() != nil || !service.Status().Active {
				a.profileChangeMu.Unlock()
				return
			}
			if service.ManagedHealthy(ctx) {
				failures = 0
				a.profileChangeMu.Unlock()
				continue
			}
			failures++
			if failures < managedHealthFailureLimit {
				a.profileChangeMu.Unlock()
				continue
			}
			if recoveries >= managedHealthRecoveryLimit {
				service.Suspend(ctx)
				a.profileChangeMu.Unlock()
				a.TriggerTrayUpdate()
				return
			}
			status := service.RevalidateActive(ctx)
			recoveries++
			failures = 0
			a.profileChangeMu.Unlock()
			a.TriggerTrayUpdate()
			if !status.Active {
				return
			}
		}
	}()
}

func (a *App) shutdown(ctx context.Context) {
	a.mu.Lock()
	a.closing = true
	autoTuneCancel := a.autoTuneCancel
	vNextCancel := a.vNextCancel
	a.vNextCancel = nil
	autoReconnectCancel := a.autoReconnectCancel
	startupCancel := a.startupCancel
	managedHealthCancel := a.managedHealthCancel
	trayCancel := a.trayCancel
	a.mu.Unlock()
	a.doctorMu.Lock()
	doctorCancel := a.doctorCancel
	a.doctorMu.Unlock()
	a.health.reset()
	if trayCancel != nil {
		trayCancel()
	}
	a.quitTray()
	if doctorCancel != nil {
		doctorCancel()
	}
	if vNextCancel != nil {
		vNextCancel()
	}
	if autoTuneCancel != nil {
		autoTuneCancel()
	}
	if startupCancel != nil {
		startupCancel()
	}
	if managedHealthCancel != nil {
		managedHealthCancel()
	}
	if autoReconnectCancel != nil {
		autoReconnectCancel()
	}
	a.startupWG.Wait()
	a.managedHealthWG.Wait()
	a.autoTuneWG.Wait()
	a.autoReconnectWG.Wait()
	a.profileChangeMu.Lock()
	defer a.profileChangeMu.Unlock()
	a.mu.Lock()
	vNextService := a.vNextService
	a.mu.Unlock()
	if vNextService != nil {
		vNextService.InvalidateGrants()
		if state := vNextService.Suspend(ctx); state.State == "STATE_RESTORE_FAILED" {
			engine.GetLogger().Error("App", "Managed vNext restoration failed during shutdown")
		}
	}
	_ = a.manager.Stop()
	if err := engine.CleanupExtractedAssets(); err != nil {
		engine.GetLogger().Warnf("App", "Runtime cleanup failed: %v", err)
	}
}

func (a *App) isAutoTuneInFlight() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.autoTuneCancel != nil || a.vNextCancel != nil
}

func formatTrayStatusLabel(status providers.Status, profile string, autoTuning bool, managed AutoTuneVNextManagedStatus) (string, bool) {
	switch {
	case autoTuning:
		return "Статус: Автоподбор...", false
	case managed.State == "STATE_RESTORE_FAILED":
		return "Статус: Требуется восстановление исходного состояния", true
	case managed.Active:
		if managed.StrategyID != "" {
			return fmt.Sprintf("Статус: Управляемая стратегия (%s)", managed.StrategyID), true
		}
		return "Статус: Управляемая стратегия", true
	case status == providers.StatusRunning:
		if profile != "" {
			return fmt.Sprintf("Статус: Подключено (%s)", profile), true
		}
		return "Статус: Подключено", true
	case status == providers.StatusStarting:
		return "Статус: Подключение...", false
	case status == providers.StatusError:
		return "Статус: Ошибка", false
	default:
		return "Статус: Отключено", false
	}
}

func (a *App) TriggerTrayUpdate() {
	if a.trayUpdateTrigger == nil {
		return
	}
	select {
	case a.trayUpdateTrigger <- struct{}{}:
	default:
	}
}

func (a *App) GetEngineNames() []string {
	return a.manager.GetEngineNames()
}

// disableManagedVNextIntent runs inside the mutation coordinator for explicit
// legacy takeover. It clears dormant intent as well as live managed ownership.
func (a *App) disableManagedVNextIntent(ctx context.Context) error {
	a.mu.Lock()
	service := a.vNextService
	a.mu.Unlock()
	if service == nil {
		firstErr := clearVNextManagedState()
		if gErr := clearVNextGraphState(); gErr != nil && firstErr == nil {
			firstErr = gErr
		}
		return firstErr
	}
	service.InvalidateGrants()
	state := service.Revert(ctx)
	if state.State == "STATE_RESTORE_FAILED" {
		return errors.New("managed vNext restore failed")
	}
	if state.State == "PERSISTENCE_UPDATE_FAILED" {
		return errors.New("managed vNext persistence update failed")
	}
	return nil
}

func (a *App) GetProfiles(engineName string) []string {
	return a.manager.GetProfiles(engineName)
}

func (a *App) beginManualProfileChange() bool {
	a.mu.Lock()
	startupCancel := a.startupCancel
	managedHealthCancel := a.managedHealthCancel
	autoTuneCancel := a.autoTuneCancel
	vNextCancel := a.vNextCancel
	a.vNextCancel = nil
	autoReconnectCancel := a.autoReconnectCancel
	a.mu.Unlock()
	if startupCancel != nil {
		startupCancel()
	}
	if managedHealthCancel != nil {
		managedHealthCancel()
	}
	if vNextCancel != nil {
		vNextCancel()
	}
	if autoTuneCancel != nil {
		autoTuneCancel()
	}
	if autoReconnectCancel != nil {
		autoReconnectCancel()
	}
	a.startupWG.Wait()
	a.managedHealthWG.Wait()
	a.autoTuneWG.Wait()
	// Recovery holds this same lock. Only shutdown waits for monitor goroutines.
	a.profileChangeMu.Lock()
	a.mu.Lock()
	if a.closing {
		a.mu.Unlock()
		a.profileChangeMu.Unlock()
		return false
	}
	a.profileChange = true
	a.mu.Unlock()
	a.health.reset()
	return true
}

func (a *App) endManualProfileChange() {
	a.mu.Lock()
	a.profileChange = false
	a.mu.Unlock()
	a.resumeAutoReconnect()
	a.profileChangeMu.Unlock()
}

func (a *App) StartEngine(engineName string, profileName string) (err error) {
	manualChangeStarted := false
	defer func() {
		if r := recover(); r != nil {
			if manualChangeStarted {
				a.endManualProfileChange()
			}
			err = fmt.Errorf("StartEngine panic: %v", r)
			appRuntimeLogErrorf(a.ctx, "%v", err)
		}
	}()

	logger := engine.GetLogger()
	notifMgr := engine.GetNotificationManager()
	if !a.beginManualProfileChange() {
		return fmt.Errorf("application is shutting down")
	}
	manualChangeStarted = true
	defer func() {
		if manualChangeStarted {
			a.endManualProfileChange()
			manualChangeStarted = false
		}
	}()

	if engineName == "" || engineName == " " {
		engines := a.manager.GetEngineNames()
		if len(engines) > 0 {
			engineName = engines[0]
		}
	}

	if profileName == "" || profileName == " " {
		profiles := a.manager.GetProfiles(engineName)
		if len(profiles) > 0 {
			profileName = profiles[0]
		}
	}

	logger.Infof("App", "StartEngine called: engine=%s, profile=%s", engineName, profileName)
	appRuntimeLogInfof(a.ctx, "StartEngine called: engine=%s, profile=%s", engineName, profileName)

	// Check admin privileges
	logger.Info("App", "Checking administrator privileges...")
	appRuntimeLogInfo(a.ctx, "Checking admin privileges...")

	hasPriv, err := appCheckAdminPrivileges()
	if err != nil {
		logger.Errorf("App", "Privilege check error: %v", err)
		appRuntimeLogErrorf(a.ctx, "Privilege check error: %v", err)
		notifMgr.Error("Ошибка прав", "Не удалось проверить права администратора")
		appRuntimeEventsEmit(a.ctx, "privilege_error", fmt.Sprintf("Privilege check failed: %v", err))
		return err
	}

	logger.Infof("App", "Privilege check result: admin=%v", hasPriv)
	appRuntimeLogInfof(a.ctx, "Privilege check result: %v", hasPriv)

	if !hasPriv {
		logger.Error("App", "Administrator privileges required but not granted")
		appRuntimeLogError(a.ctx, "Administrator privileges required")
		if runtime.GOOS == "darwin" {
			notifMgr.Error("Ошибка прав", "Запустите приложение с правами sudo/root")
			appRuntimeEventsEmit(a.ctx, "privilege_error", "Требуются права root (sudo). Перезапустите приложение с правами root для управления pf.")
		} else {
			notifMgr.Error("Ошибка прав", "Запустите приложение от имени администратора")
			appRuntimeEventsEmit(a.ctx, "privilege_error", "Требуются права администратора. Перезапустите приложение от имени администратора.")
		}
		return fmt.Errorf("administrator privileges required")
	}

	logger.Info("App", "Administrator privileges confirmed")

	if profileName == customlua.Profile {
		if _, err := customlua.LoadValidated(); err != nil {
			appRuntimeEventsEmit(a.ctx, "engine_error", err.Error())
			return err
		}
	}

	if err := a.disableManagedVNextIntent(a.ctx); err != nil {
		logger.Errorf("App", "Managed vNext takeover failed: %v", err)
		return fmt.Errorf("managed vNext takeover failed: %w", err)
	}

	logger.Infof("App", "Starting engine: %s with profile: %s", engineName, profileName)
	logger.Infof("App", "Available engines: %v", a.manager.GetEngineNames())
	appRuntimeLogInfof(a.ctx, "Starting engine: %s with profile: %s", engineName, profileName)
	appRuntimeLogInfof(a.ctx, "Available engines: %v", a.manager.GetEngineNames())

	appRuntimeLogInfo(a.ctx, "About to call manager.Start...")
	err = a.manager.Start(a.ctx, engineName, profileName)
	logger.Infof("App", "Manager.Start returned: err=%v", err)
	appRuntimeLogInfof(a.ctx, "Manager.Start returned: err=%v", err)

	if err == nil {
		logger.Infof("App", "Engine started successfully: %s", profileName)
		if saveErr := engine.SaveLastProfile(profileName); saveErr != nil {
			logger.Warnf("App", "Could not persist last profile: %v", saveErr)
		}
		appRuntimeEventsEmit(a.ctx, "profile_changed", profileName)
		notifMgr.Success("Успешный запуск", fmt.Sprintf("Профиль: %s", profileName))
		appRuntimeEventsEmit(a.ctx, "status_changed", "Running")
		appRuntimeLogInfof(a.ctx, "Started: %s", profileName)
	} else {
		logger.Errorf("App", "Failed to start engine: %v", err)
		notifMgr.Error("Ошибка запуска", fmt.Sprintf("Не удалось произвести запуск: %v", err))
		appRuntimeLogErrorf(a.ctx, "Start failed: %v", err)
		appRuntimeEventsEmit(a.ctx, "engine_error", err.Error())
	}
	a.endManualProfileChange()
	manualChangeStarted = false
	return err
}
func (a *App) StopEngine() error {
	if !a.beginManualProfileChange() {
		return fmt.Errorf("application is shutting down")
	}
	defer a.endManualProfileChange()
	if err := a.disableManagedVNextIntent(a.ctx); err != nil {
		return err
	}
	if err := a.manager.Stop(); err != nil {
		appRuntimeEventsEmit(a.ctx, "engine_error", err.Error())
		return err
	}
	appRuntimeEventsEmit(a.ctx, "status_changed", string(providers.StatusStopped))
	return nil
}

func (a *App) GetStatus() string {
	return string(a.manager.GetStatus())
}
func (a *App) GetStatusInfo() map[string]interface{} {
	return a.manager.GetStatusInfo()
}

func (a *App) GetLogs() []string {
	return a.manager.GetLogs()
}

func (a *App) GetStructuredLogs() []string {
	logger := engine.GetLogger()
	return logger.GetEntriesFormatted()
}

func (a *App) RunDiagnostics() []engine.DiagnosticResult {
	return engine.RunDiagnostics()
}

// StartDoctor starts the Doctor diagnostics asynchronously in a background goroutine
// and immediately returns the run metadata (runId, mode, total) so the frontend
// never displays 0 / ? while waiting for the first probe.
func (a *App) StartDoctor(mode string) (*engine.DoctorRunStart, error) {
	logger := engine.GetLogger()
	logger.Infof("App", "StartDoctor requested (mode=%s)", mode)

	if mode != "extended" {
		mode = "quick"
	}

	a.doctorMu.Lock()
	if a.doctorCancel != nil {
		logger.Info("App", "Cancelling previous active Doctor run before starting new one")
		a.doctorCancel()
	}

	runID := fmt.Sprintf("doc_%d", time.Now().UnixNano())
	a.doctorRunID = runID

	timeout := 25 * time.Second
	if mode == "extended" {
		timeout = 50 * time.Second
	}
	docCtx, cancel := context.WithTimeout(context.Background(), timeout)
	a.doctorCancel = cancel

	totalChecks := engine.ComputeDoctorTotalChecks(mode)
	now := time.Now()

	startPayload := &engine.DoctorRunStart{
		RunID:     runID,
		Mode:      mode,
		Total:     totalChecks,
		StartedAt: now,
	}

	a.doctorState = &engine.DoctorRunState{
		RunID:     runID,
		Mode:      mode,
		Status:    "running",
		Total:     totalChecks,
		StartedAt: now,
	}
	a.doctorMu.Unlock()

	a.health.reset()
	// Emit initial start event
	wailsruntime.EventsEmit(a.ctx, "doctor_start", startPayload)

	// Launch background execution
	go func(targetRunID string, ctx context.Context) {
		defer func() {
			a.doctorMu.Lock()
			if a.doctorRunID == targetRunID {
				a.doctorCancel = nil
			}
			a.doctorMu.Unlock()
		}()

		activeProfile := a.manager.CurrentProfileName("")

		onProgress := func(p engine.DoctorProgress) {
			p.RunID = targetRunID
			a.doctorMu.Lock()
			if a.doctorState != nil && a.doctorState.RunID == targetRunID {
				a.doctorState.Completed = p.Completed
				a.doctorState.Total = p.Total
				a.doctorState.Percent = p.Percent
				a.doctorState.Running = p.Running
				a.doctorState.LastCompleted = p.LastCompleted
				a.doctorState.ElapsedMs = p.ElapsedMs
			}
			a.doctorMu.Unlock()
			wailsruntime.EventsEmit(a.ctx, "doctor_progress", p)
		}

		res, err := engine.RunDoctorWithProgress(ctx, mode, activeProfile, a.manager.GetStatus(), onProgress)

		a.doctorMu.Lock()
		defer a.doctorMu.Unlock()

		if a.doctorRunID != targetRunID {
			// Stale run, ignore completion
			return
		}

		if err != nil {
			if errors.Is(err, context.Canceled) {
				if a.doctorState != nil {
					a.doctorState.Status = "cancelled"
				}
				wailsruntime.EventsEmit(a.ctx, "doctor_cancelled", targetRunID)
				logger.Infof("App", "Doctor run %s was cancelled", targetRunID)
			} else {
				if a.doctorState != nil {
					a.doctorState.Status = "error"
					a.doctorState.Error = err.Error()
				}
				wailsruntime.EventsEmit(a.ctx, "doctor_error", map[string]interface{}{
					"runId": targetRunID,
					"error": err.Error(),
				})
				logger.Warnf("App", "Doctor run %s ended with error: %v", targetRunID, err)
			}
			return
		}

		if a.doctorState != nil {
			a.doctorState.Status = "completed"
			a.doctorState.Result = res
			a.doctorState.Percent = 100
		}
		wailsruntime.EventsEmit(a.ctx, "doctor_complete", map[string]interface{}{
			"runId":  targetRunID,
			"result": res,
		})
		logger.Infof("App", "Doctor run %s completed successfully in %v", targetRunID, res.Duration)
	}(runID, docCtx)

	return startPayload, nil
}

// GetDoctorRunState returns the current snapshot of the Doctor background job.
func (a *App) GetDoctorRunState(runID string) *engine.DoctorRunState {
	a.doctorMu.Lock()
	defer a.doctorMu.Unlock()

	if a.doctorState == nil {
		return nil
	}
	if runID != "" && a.doctorState.RunID != runID {
		return nil
	}

	snap := *a.doctorState
	return &snap
}

// RunDoctor provides a blocking synchronous check (for CLI / headless callers).
func (a *App) RunDoctor(mode string) (*engine.DoctorResult, error) {
	a.health.reset()
	logger := engine.GetLogger()
	logger.Infof("App", "RunDoctor (sync) requested (mode=%s)", mode)
	activeProfile := a.manager.CurrentProfileName("")
	return engine.RunDoctor(a.ctx, mode, activeProfile, a.manager.GetStatus())
}

func (a *App) CancelDoctor(runID string) {
	logger := engine.GetLogger()
	logger.Infof("App", "CancelDoctor called for runId=%s", runID)

	a.doctorMu.Lock()
	defer a.doctorMu.Unlock()

	if a.doctorCancel != nil {
		if runID == "" || runID == a.doctorRunID {
			a.doctorCancel()
			a.doctorCancel = nil
			if a.doctorState != nil {
				a.doctorState.Status = "cancelled"
			}
			wailsruntime.EventsEmit(a.ctx, "doctor_cancelled", runID)
			logger.Info("App", "Doctor run cancelled successfully")
		}
	}
}

func (a *App) ClearDiscordCache(closeIfRunning bool) (*engine.DiscordCacheCleanupResult, error) {
	logger := engine.GetLogger()
	notifMgr := engine.GetNotificationManager()

	logger.Infof("App", "Clearing Discord cache (closeIfRunning=%v)", closeIfRunning)
	res := engine.ClearDiscordCacheWithOptions(closeIfRunning)
	if res.Status == "RUNNING" {
		return res, nil
	}

	switch res.Status {
	case "SUCCESS":
		notifMgr.Success("Кэш очищен", res.Message)
	case "PARTIAL":
		notifMgr.Warning("Очищено частично", res.Message)
	case "NO_CACHE_FOUND":
		notifMgr.Info("Кэш Discord", res.Message)
	default:
		notifMgr.Error("Ошибка очистки", res.Message)
	}

	logger.Infof("App", "Discord cache cleanup finished: status=%s, freed=%d bytes, running=%v, failures=%d",
		res.Status, res.BytesFreed, res.DiscordRunning, len(res.Failures))

	return res, nil
}

// Strategy Lab & Intelligence APIs
func (a *App) RunStrategyLab(targetHost, servicePreset, protocol string, customArgs []string) (*engine.StrategyLabReport, error) {
	a.health.reset()
	cfg := engine.StrategyLabTargetConfig{
		TargetHost:          targetHost,
		ServicePreset:       servicePreset,
		Protocol:            protocol,
		CustomCandidateArgs: customArgs,
	}
	ctrl := &appProviderController{app: a}
	onProgress := func(p engine.StrategyLabProgress) {
		wailsruntime.EventsEmit(a.ctx, "strategy_lab_progress", p)
	}
	return engine.RunStrategyLab(a.ctx, ctrl, cfg, onProgress)
}

func (a *App) SaveDiscoveredProfile(name string, candidate engine.StrategyCandidate, targetHost string) error {
	profile, err := engine.SaveDiscoveredProfile(name, candidate, targetHost)
	if err != nil {
		return err
	}
	a.manager.RegisterProfile("", profile.Name, profile.Args)
	wailsruntime.EventsEmit(a.ctx, "engines_changed", a.manager.GetEngineNames())
	return nil
}

// AutoHostlist APIs
func (a *App) GetAutoHostlistEntries() []engine.AutoHostlistEntry {
	return engine.GetAutoHostlistManager().GetEntries()
}

func (a *App) AddAutoHostlistDomain(domain, reason string) error {
	return engine.GetAutoHostlistManager().AddDomain(domain, reason)
}

func (a *App) executeWithAutoHostlistPause(fn func() error) error {
	if a.manager == nil {
		return fn()
	}
	a.profileChangeMu.Lock()
	defer a.profileChangeMu.Unlock()

	activeProfile := a.manager.ActiveProfileName()
	activeEngine := a.manager.ActiveEngineName()
	isRunning := a.manager.GetStatus() == providers.StatusRunning
	isAutoHostlist := strings.Contains(activeProfile, "AutoHostlist")

	if isRunning && isAutoHostlist && activeEngine != "" {
		engine.GetLogger().Info("AutoHostlist", "[AUTOHOSTLIST] pausing active profile for exclusive mutation transaction")
		stopErr := a.manager.Stop()
		if stopErr != nil {
			engine.GetLogger().Errorf("AutoHostlist", "[AUTOHOSTLIST] aborting mutation: failed to stop active profile: %v", stopErr)
			return fmt.Errorf("failed to pause AutoHostlist engine before mutation: %w", stopErr)
		}

		// Verify provider status is actually stopped
		if a.manager.GetStatus() != providers.StatusStopped {
			engine.GetLogger().Error("AutoHostlist", "[AUTOHOSTLIST] aborting mutation: provider did not transition to StatusStopped")
			return errors.New("engine failed to reach StatusStopped state before mutation")
		}

		mutationErr := fn()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		startErr := a.manager.Start(ctx, activeEngine, activeProfile)
		if startErr != nil {
			engine.GetLogger().Errorf("AutoHostlist", "[AUTOHOSTLIST] CRITICAL: failed to restart profile %s after mutation: %v", activeProfile, startErr)
			if mutationErr != nil {
				return fmt.Errorf("mutation failed (%v) and failed to resume profile: %w", mutationErr, startErr)
			}
			return fmt.Errorf("mutation succeeded but failed to resume AutoHostlist engine: %w", startErr)
		}

		engine.GetLogger().Info("AutoHostlist", "[AUTOHOSTLIST] resumed active profile after mutation transaction")
		return mutationErr
	}

	return fn()
}

func (a *App) RemoveAutoHostlistDomain(domain string) error {
	return a.executeWithAutoHostlistPause(func() error {
		return engine.GetAutoHostlistManager().RemoveDomain(domain)
	})
}

func (a *App) ClearAutoHostlist() error {
	return a.executeWithAutoHostlistPause(func() error {
		return engine.GetAutoHostlistManager().ClearDynamicList()
	})
}

func (a *App) PromoteAutoHostlistDomain(domain, targetList string) error {
	return a.executeWithAutoHostlistPause(func() error {
		return engine.GetAutoHostlistManager().PromoteDomain(domain, targetList)
	})
}

// Adaptive state APIs
func (a *App) GetAdaptiveHostStates() []engine.AdaptiveHostState {
	return engine.GetAdaptiveStateTracker().GetHostStates()
}

func (a *App) ResetAdaptiveHostState() {
	engine.GetAdaptiveStateTracker().ResetState()
}

func (a *App) RunBypassComparison() (*engine.BypassComparisonResult, error) {
	logger := engine.GetLogger()
	logger.Info("App", "A/B bypass comparison requested")
	ctrl := &appProviderController{app: a}
	return engine.RunBypassComparison(a.ctx, ctrl, engine.GetQuickDiagnosticProbes())
}

func (a *App) GenerateDoctorReport(result *engine.DoctorResult) string {
	if result == nil {
		return ""
	}
	return result.FormatMarkdownReport()
}

func (a *App) OpenLogsFolder() error {
	return engine.OpenLogsFolder()
}

func (a *App) OpenCurrentLogFile() error {
	return engine.OpenCurrentLogFile()
}

func (a *App) CheckAllUpdates() (*engine.SystemUpdateOverview, error) {
	return engine.CheckAllComponents(a.ctx, engine.Version)
}

func (a *App) GetSystemComponentState() *engine.SystemComponentState {
	return engine.GetSystemComponentState()
}

func (a *App) GetAutoStartTaskInfo() (*engine.TaskRegistrationInfo, error) {
	return engine.QueryAutoStartTaskRegistration()
}

type appProviderController struct {
	app *App
}

func (c *appProviderController) CurrentProfile() string {
	return c.app.manager.CurrentProfileName("")
}
func (c *appProviderController) GetStatus() providers.Status {
	return c.app.manager.GetStatus()
}

func (c *appProviderController) Start(ctx context.Context, profile string) error {
	return c.app.StartEngine("", profile)
}

func (c *appProviderController) Stop() error {
	return c.app.StopEngine()
}

func (a *App) GetSettings() (*engine.Settings, error) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	return engine.GetSettings()
}

func (a *App) SaveSettings(next *engine.Settings) error {
	if next == nil {
		return errors.New("settings cannot be nil")
	}
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	prev, err := engine.GetSettings()
	if err != nil {
		return err
	}
	auto := prev.AutoStart != next.AutoStart || next.AutoStart && prev.StartMinimized != next.StartMinimized
	dns := prev.SecureDNS != next.SecureDNS
	tcp := next.EnableTCPTimestamps && !prev.EnableTCPTimestamps
	if (auto && (dns || tcp)) || (tcp && dns) {
		return errors.New("меняйте системные настройки по одной")
	}
	if dns || tcp {
		release, err := engine.GetCoordinator().Acquire(engine.OpNetworkSettings, "settings", false)
		if err != nil {
			return err
		}
		defer release()
		defer a.health.reset()
	}
	// The OS autostart entry reads StartMinimized from the saved preferences.
	// Roll back the preference on failure without overwriting newer favorites.
	if err := engine.SavePreferences(*next); err != nil {
		return err
	}
	switch {
	case auto:
		err = appApplyAutoStart(next.AutoStart)
	case dns:
		err = appSetSecureDNS(next.SecureDNS)
	case tcp:
		if runtime.GOOS == "darwin" {
			err = errors.New("TCP timestamps уже включены в macOS")
		} else {
			err = appEnableTimestamps()
		}
	}
	if err != nil {
		if rollback := engine.SavePreferences(*prev); rollback != nil {
			return errors.Join(err, fmt.Errorf("не удалось восстановить файл настроек: %w", rollback))
		}
		return err
	}
	if prev.AutoReconnect != next.AutoReconnect {
		if next.AutoReconnect {
			a.resumeAutoReconnect()
		} else {
			a.stopAutoReconnect()
		}
	}
	return nil
}

func (a *App) AutoTune() string {
	fail := func(err error) string {
		engine.GetLogger().Errorf("AutoTune", "%v", err)
		appRuntimeEventsEmit(a.ctx, "autotune_log", err.Error())
		appRuntimeEventsEmit(a.ctx, "autotune_complete", map[string]any{"success": false, "error": err.Error()})
		return "Failed"
	}
	if status := a.GetAutoTuneVNextManagedStatus(); status.Active || status.State == "STATE_RESTORE_FAILED" {
		return fail(errors.New("Сначала отключите управляемую стратегию или завершите восстановление"))
	}
	release, err := engine.GetCoordinator().Acquire(engine.OpAutoTune, "legacy", false)
	if err != nil {
		return fail(err)
	}
	defer release()
	if !a.beginManualProfileChange() {
		return fail(errors.New("Приложение завершает работу"))
	}

	tuneCtx, cancel := context.WithCancel(a.ctx)
	a.mu.Lock()
	a.autoTuneCancel = cancel
	a.autoTuneWG.Add(1)
	a.mu.Unlock()
	engine.GetCoordinator().SetCancelFunc(cancel)
	defer func() {
		cancel()
		a.mu.Lock()
		a.autoTuneCancel = nil
		a.mu.Unlock()
		a.endManualProfileChange()
		a.autoTuneWG.Done()
	}()

	appRuntimeEventsEmit(a.ctx, "autotune_start", true)
	assets, err := engine.ExtractAssets()
	if err != nil {
		return fail(fmt.Errorf("Не удалось извлечь файлы движка: %w", err))
	}
	provider := providers.NewAutoTuneProvider(assets.BinDir, assets.LuaDir, assets.ListDir, assets.EngineSHA256)
	if provider == nil {
		return fail(errors.New("Движок не найден"))
	}
	profiles := engine.PrepareAutoTuneProfiles(provider, assets.LuaDir)
	progress := func(step, total int, profile string, okCount, totalTargets int, msg string) {
		appRuntimeEventsEmit(a.ctx, "autotune_progress", map[string]any{
			"step": step, "total": total, "percent": step * 100 / max(total, 1),
			"profile": profile, "okCount": okCount, "totalTargets": totalTargets, "msg": msg,
		})
	}
	result, err := a.runLegacyBenchmark(tuneCtx, provider, profiles, progress, engine.DefaultAutoTuneOptions())
	if err != nil {
		return fail(err)
	}
	if result.NoActionNeeded {
		appRuntimeEventsEmit(a.ctx, "autotune_log", result.Explanation)
		appRuntimeEventsEmit(a.ctx, "autotune_complete", map[string]any{"success": true, "message": result.Explanation})
		return "NO_ACTION_NEEDED"
	}
	if err := engine.SaveLastProfile(result.ProfileName); err != nil {
		engine.GetLogger().Warnf("AutoTune", "Could not persist winner: %v", err)
	}
	appRuntimeEventsEmit(a.ctx, "autotune_log", result.Explanation)
	appRuntimeEventsEmit(a.ctx, "autotune_complete", map[string]any{"success": true, "profile": result.ProfileName})
	return result.ProfileName
}

// The temporary provider must release its capture before we restart the user's
// profile. Report completion only after that restoration has actually succeeded.
func (a *App) runLegacyBenchmark(ctx context.Context, provider providers.BypassProvider, profiles []engine.Profile, progress engine.AutoTuneProgressFn, options engine.AutoTuneOptions) (result *engine.AutoTuneResult, err error) {
	if status := a.GetAutoTuneVNextManagedStatus(); status.Active || status.State == "STATE_RESTORE_FAILED" {
		return nil, errors.New("Управляемая стратегия занята")
	}
	previous := newProductRuntimeProvider(a.manager)
	if err := previous.validateRestorableState(); err != nil {
		return nil, err
	}
	wasRunning := previous.GetStatus() == providers.StatusRunning
	profile := previous.CurrentProfile()
	if wasRunning {
		if progress != nil {
			progress(0, len(profiles), profile, 0, len(options.Targets), "Проверяем доступность с текущим профилем...")
		}
		healthy, err := options.MeasureCurrent(ctx)
		if err != nil {
			return nil, err
		}
		if healthy {
			return &engine.AutoTuneResult{Completed: true, NoActionNeeded: true, Explanation: "Все TLS-проверки прошли с текущим профилем. Смена профиля не требуется."}, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := previous.Stop(); err != nil {
		return nil, fmt.Errorf("Не удалось остановить текущий профиль: %w", err)
	}
	defer func() {
		if !wasRunning || (err == nil && result.Success) {
			return
		}
		a.mu.Lock()
		closing := a.closing
		a.mu.Unlock()
		if closing {
			return
		}
		if provider.GetStatus() != providers.StatusStopped {
			err = errors.Join(err, errors.New("Восстановление прервано: временный движок не подтвердил остановку"))
			return
		}
		if restoreErr := previous.Start(a.ctx, profile); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("Не удалось восстановить профиль %s: %w", profile, restoreErr))
		}
	}()

	result, err = engine.RunAutoTuneV3(ctx, provider, profiles, progress, options)
	if err != nil {
		return nil, fmt.Errorf("Автоподбор не завершён: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if result.NoActionNeeded {
		return result, nil
	}
	if err := a.disableManagedVNextIntent(ctx); err != nil {
		return nil, err
	}
	engines := a.manager.GetEngineNames()
	if len(engines) == 0 {
		return nil, errors.New("Движок не зарегистрирован")
	}
	engineName := engines[0]
	if wasRunning {
		engineName = previous.engine
	}
	if err := a.manager.Start(ctx, engineName, result.ProfileName); err != nil {
		return nil, fmt.Errorf("Не удалось активировать профиль %s: %w", result.ProfileName, err)
	}
	return result, nil
}

func (a *App) emitAutoTuneVNextProgress(ev VNextProgressEvent) {
	if a == nil || a.ctx == nil {
		return
	}
	appRuntimeEventsEmit(a.ctx, "autotune_vnext_progress", ev)
}

// AutoTuneVNext runs the primary product vNext experiment path.
func (a *App) AutoTuneVNext(target string, controls []string) AutoTuneVNextResult {
	if !a.beginManualProfileChange() {
		return productVNextFailure(autotunevnext.StatusCancelled, "", "", "APPLICATION_SHUTTING_DOWN")
	}
	defer a.endManualProfileChange()
	a.mu.Lock()
	if a.closing || a.autoTuneCancel != nil {
		a.mu.Unlock()
		return productVNextFailure(autotunevnext.StatusInconclusive, "", "", "OPERATION_CONFLICT")
	}
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	runCtx, cancel := context.WithCancel(parent)
	a.autoTuneCancel = cancel
	a.vNextCancel = cancel
	a.autoTuneWG.Add(1)
	assets := a.assets
	service := a.vNextService
	newService := a.newVNextService
	if service == nil && assets != nil {
		if newService == nil {
			newService = newProductVNextService
		}
		service = newService(a.manager, assets)
		a.vNextService = service
	}
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.autoTuneCancel = nil
		a.vNextCancel = nil
		a.mu.Unlock()
		a.autoTuneWG.Done()
		a.TriggerTrayUpdate()
	}()
	if assets == nil || service == nil {
		a.emitAutoTuneVNextProgress(VNextProgressEvent{Stage: "preflight", Message: "Проверка ресурсов движка...", Percent: 10})
		a.emitAutoTuneVNextProgress(VNextProgressEvent{Stage: "complete", Message: "Ресурсы движка недоступны.", Percent: 100})
		return productVNextFailure(autotunevnext.StatusPreflightFailed, "", "", "PRODUCT_ASSETS_UNAVAILABLE")
	}
	result := service.RunWithProgress(runCtx, AutoTuneVNextRequest{Target: target, Controls: controls}, a.emitAutoTuneVNextProgress)
	engine.GetLogger().Infof("AutoTuneVNext", "status=%s backend=%s restored=%t", result.Status, result.Backend, result.StateRestored)
	return result
}

// GetAutoTuneVNextExperimentConfig exposes product-owned target presets for
// the primary vNext flow. Legacy AutoTune targets remain untouched.
func (a *App) GetAutoTuneVNextExperimentConfig() AutoTuneVNextExperimentConfig {
	return productVNextExperimentConfig()
}

// RunExperimentalAutoTuneVNext resolves a product preset or validated custom
// HTTPS URL and always supplies the protected product control.
func (a *App) RunExperimentalAutoTuneVNext(presetID string, customTarget string) AutoTuneVNextResult {
	target, controls, _, err := resolveProductVNextExperimentTarget(presetID, customTarget)
	if err != nil {
		return productVNextFailure(autotunevnext.StatusPreflightFailed, "", "", "INVALID_EXPERIMENTAL_TARGET")
	}
	return a.AutoTuneVNext(target, controls)
}

// CancelAutoTuneVNext cancels an in-flight single-host or ServiceGraph AutoTune
// vNext run and reports whether an active run was cancelled.
func (a *App) CancelAutoTuneVNext() bool {
	a.mu.Lock()
	cancel := a.vNextCancel
	a.vNextCancel = nil
	a.mu.Unlock()
	if cancel == nil {
		return false
	}
	cancel()
	return true
}

// GetAutoTuneVNextHistorySummary returns redacted outcome-ledger statistics and
// local context-key readiness without mutating state.
func (a *App) GetAutoTuneVNextHistorySummary() VNextHistorySummary {
	return readVNextHistorySummary()
}

// ClearAutoTuneVNextHistory atomically clears the local outcome ledger file.
func (a *App) ClearAutoTuneVNextHistory() error {
	return clearVNextHistory()
}

// GetAutoTuneVNextServicePresets returns the bounded built-in multi-host
// ServiceGraph presets (<= 4 hosts).
func (a *App) GetAutoTuneVNextServicePresets() []VNextServicePreset {
	return productVNextServicePresets()
}

// AutoTuneVNextServiceGraph previews or revalidates and applies a specific strategy.
func (a *App) AutoTuneVNextServiceGraph(presetID, applyStrategyID string) (VNextServiceGraphResult, error) {
	if _, _, err := lookupProductServiceGraphPreset(presetID); err != nil {
		return graphFailureResult(strings.TrimSpace(presetID), []string{}, string(autotunevnext.StatusPreflightFailed), "Неизвестный пресет сервиса.", "INVALID_SERVICE_PRESET"), err
	}
	if !a.beginManualProfileChange() {
		return graphFailureResult(strings.TrimSpace(presetID), []string{}, string(autotunevnext.StatusCancelled), "Приложение завершает работу.", "APPLICATION_SHUTTING_DOWN"), nil
	}
	defer a.endManualProfileChange()

	a.mu.Lock()
	if a.closing || a.autoTuneCancel != nil {
		a.mu.Unlock()
		return graphFailureResult(strings.TrimSpace(presetID), []string{}, string(autotunevnext.StatusInconclusive), "Другая операция автоподбора уже выполняется.", "OPERATION_CONFLICT"), nil
	}
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	runCtx, cancel := context.WithCancel(parent)
	a.autoTuneCancel = cancel
	a.vNextCancel = cancel
	a.autoTuneWG.Add(1)
	assets := a.assets
	service := a.vNextService
	newService := a.newVNextService
	if service == nil && assets != nil {
		if newService == nil {
			newService = newProductVNextService
		}
		service = newService(a.manager, assets)
		a.vNextService = service
	}
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.autoTuneCancel = nil
		a.vNextCancel = nil
		a.mu.Unlock()
		a.autoTuneWG.Done()
		a.TriggerTrayUpdate()
	}()

	_, hosts, _ := lookupProductServiceGraphPreset(presetID)
	if assets == nil || service == nil {
		a.emitAutoTuneVNextProgress(VNextProgressEvent{Stage: "preflight", Message: "Проверка ресурсов движка...", Percent: 10})
		a.emitAutoTuneVNextProgress(VNextProgressEvent{Stage: "complete", Message: "Ресурсы движка недоступны.", Percent: 100})
		return graphFailureResult(strings.ToLower(strings.TrimSpace(presetID)), hosts, string(autotunevnext.StatusPreflightFailed), "Ресурсы движка недоступны.", "PRODUCT_ASSETS_UNAVAILABLE"), nil
	}
	res, err := service.RunServiceGraph(runCtx, presetID, applyStrategyID, a.emitAutoTuneVNextProgress)
	if res.Applied {
		a.startManagedVNextHealthMonitor(parent, service)
	}
	engine.GetLogger().Infof("AutoTuneVNextGraph", "preset=%s status=%s applied=%t", res.PresetID, res.Status, res.Applied)
	return res, err
}

// RevertAutoTuneVNextServiceGraph restores direct connectivity and clears any
// active or persisted ServiceGraph intent.
func (a *App) RevertAutoTuneVNextServiceGraph() error {
	if !a.beginManualProfileChange() {
		return errors.New("application is shutting down")
	}
	defer a.endManualProfileChange()
	a.mu.Lock()
	if a.closing || a.autoTuneCancel != nil {
		a.mu.Unlock()
		return errors.New("autotune operation conflict")
	}
	service := a.vNextService
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	a.autoTuneCancel = cancel
	a.autoTuneWG.Add(1)
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.autoTuneCancel = nil
		a.mu.Unlock()
		a.autoTuneWG.Done()
		a.TriggerTrayUpdate()
	}()
	if service == nil {
		return clearVNextGraphState()
	}
	return service.RevertServiceGraph(ctx)
}

func (a *App) ApplyAutoTuneVNextSelection(token string) AutoTuneVNextManagedStatus {
	if !a.beginManualProfileChange() {
		return AutoTuneVNextManagedStatus{State: "NOT_APPLIED"}
	}
	defer a.endManualProfileChange()
	a.mu.Lock()
	if a.closing || a.autoTuneCancel != nil {
		a.mu.Unlock()
		return AutoTuneVNextManagedStatus{State: "NOT_APPLIED"}
	}
	service := a.vNextService
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	a.autoTuneCancel = cancel
	a.autoTuneWG.Add(1)
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.autoTuneCancel = nil
		a.mu.Unlock()
		a.autoTuneWG.Done()
		a.TriggerTrayUpdate()
	}()
	if service == nil {
		return AutoTuneVNextManagedStatus{State: "NOT_APPLIED"}
	}
	status := service.Apply(ctx, token)
	if status.State == "APPLIED" && status.Active {
		a.startManagedVNextHealthMonitor(parent, service)
	}
	return status
}

// RevertAutoTuneVNext is the explicit user semantic: restore direct state and
// clear persisted managed intent.
func (a *App) RevertAutoTuneVNext() AutoTuneVNextManagedStatus {
	if !a.beginManualProfileChange() {
		return AutoTuneVNextManagedStatus{State: "NOT_APPLIED"}
	}
	defer a.endManualProfileChange()
	a.mu.Lock()
	if a.closing || a.autoTuneCancel != nil {
		a.mu.Unlock()
		return AutoTuneVNextManagedStatus{State: "NOT_APPLIED"}
	}
	service := a.vNextService
	parent := a.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	a.autoTuneCancel = cancel
	a.autoTuneWG.Add(1)
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.autoTuneCancel = nil
		a.mu.Unlock()
		a.autoTuneWG.Done()
		a.TriggerTrayUpdate()
	}()
	if service == nil {
		if err := clearVNextManagedState(); err != nil {
			return AutoTuneVNextManagedStatus{State: "PERSISTENCE_UPDATE_FAILED"}
		}
		if err := clearVNextGraphState(); err != nil {
			return AutoTuneVNextManagedStatus{State: "PERSISTENCE_UPDATE_FAILED"}
		}
		return AutoTuneVNextManagedStatus{State: "DIRECT"}
	}
	return service.Revert(ctx)
}

func (a *App) GetAutoTuneVNextManagedStatus() AutoTuneVNextManagedStatus {
	a.mu.Lock()
	service := a.vNextService
	a.mu.Unlock()
	if service != nil {
		return service.Status()
	}
	state, present, err := loadVNextManagedState()
	graphState, graphPresent, graphErr := loadVNextGraphState()
	if err != nil || graphErr != nil {
		return AutoTuneVNextManagedStatus{State: "SAVED_STRATEGY_STALE", NeedsRevalidation: true}
	}
	var singlePtr *persistedVNextState
	if present {
		singlePtr = &state
	}
	var graphPtr *persistedVNextGraphState
	if graphPresent {
		graphPtr = &graphState
	}
	owner, ownerErr := resolveManagedRuntimeOwnership(singlePtr, graphPtr)
	if ownerErr != nil {
		return AutoTuneVNextManagedStatus{State: "SAVED_STRATEGY_STALE", NeedsRevalidation: true}
	}
	switch owner {
	case ManagedRuntimeGraphManaged:
		return AutoTuneVNextManagedStatus{
			State:             "SAVED_REVALIDATION_PENDING",
			NeedsRevalidation: true,
			Target:            primaryURLForGraphPreset(graphState.ServiceID),
			StrategyID:        graphPrimaryStrategyID(graphState),
			Fingerprint:       shortManagedFingerprint(graphState.GraphFingerprint),
			Backend:           graphState.Backend,
		}
	case ManagedRuntimeSingleHost:
		return AutoTuneVNextManagedStatus{State: "SAVED_REVALIDATION_PENDING", NeedsRevalidation: true, Target: state.Target, StrategyID: state.StrategyID, Fingerprint: shortManagedFingerprint(state.Fingerprint), Backend: state.Backend}
	default:
		return AutoTuneVNextManagedStatus{State: "DIRECT"}
	}
}

func (a *App) CancelAutoTune() {
	a.mu.Lock()
	cancel := a.autoTuneCancel
	a.vNextCancel = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) GetAppVersion() string {
	return engine.Version
}

func (a *App) GetOSPlatform() string {
	return runtime.GOOS
}

// QuitApp stops the engine and terminates the application process cleanly.
//
// The actual teardown lives in App.shutdown (wails OnShutdown): it waits for
// autotune/reconnect/startup goroutines, stops the engine and removes the
// per-process runtime directory. vNext cancellation can enter one
// MaxDuration-bounded operation followed by an uncancelled
// ManagedCleanupTimeout restoration transaction. The failsafe therefore adds
// both bounds and a margin before it can force process exit.
func (a *App) QuitApp() {
	logger := engine.GetLogger()
	logger.Info("App", "QuitApp requested by user")
	a.mu.Lock()
	a.quitting = true
	a.closing = true
	a.mu.Unlock()
	appScheduleShutdownFailsafe(vNextShutdownFailsafeDelay, func() {
		logger.Warn("App", "graceful shutdown timed out, forcing exit")
		appForceProcessExit(0)
	})
	appRuntimeQuit(a.ctx)
}

func (a *App) CheckPrivileges() bool {
	hasPriv, err := checkAdminPrivileges()
	if err != nil {
		wailsruntime.LogErrorf(a.ctx, "CheckPrivileges error: %v", err)
		return false
	}
	return hasPriv
}

// CheckConflicts reports network tools, not proof of a routing or driver conflict.
func (a *App) CheckConflicts() []string {
	tools := checkConflictsImpl()
	a.health.mu.Lock()
	a.health.toolsDetected = len(tools) > 0
	a.health.toolsChecked = time.Now()
	a.health.mu.Unlock()
	return tools
}

func (a *App) ShowNotification(title string, message string) {
	notifMgr := engine.GetNotificationManager()
	notifMgr.Info(title, message)
}

// HideWindowToTray hides the window while leaving the engine running.
//
// This used to call a.manager.Stop() first, so the "Закрыть в трей" button and
// the window's ✕ (which routes here via onBeforeClose) silently tore down the
// DPI bypass. Running in the background is the entire reason the app lives in
// the tray, and nothing told the user their traffic had stopped being
// protected — the window just disappeared.
func (a *App) HideWindowToTray() {
	if a.ctx != nil && a.ctx.Value("frontend") != nil {
		wailsruntime.WindowHide(a.ctx)
	}
}

func (a *App) ShowWindowFromTray() {
	if a.ctx != nil && a.ctx.Value("frontend") != nil {
		wailsruntime.WindowShow(a.ctx)
		wailsruntime.WindowUnminimise(a.ctx)
	}
}

var editableLists = map[string]bool{
	"youtube.txt":       true,
	"discord.txt":       true,
	"other.txt":         true,
	"ipset-exclude.txt": true,
}

func (a *App) GetBypassLists() []string {
	return []string{"youtube.txt", "discord.txt", "other.txt", "ipset-exclude.txt"}
}

func (a *App) ReadBypassList(name string) (string, error) {
	if !editableLists[name] {
		return "", fmt.Errorf("file access denied")
	}
	listsDir, err := engine.GetListsDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(listsDir, name)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

func (a *App) SaveBypassList(name string, content string) error {
	if !editableLists[name] {
		return fmt.Errorf("file access denied")
	}
	return engine.SaveUserList(name, content)
}

func (a *App) SaveCustomScript(content string) error {
	return engine.SaveCustomScript(content)
}

func (a *App) LoadCustomScript() (string, error) {
	return engine.LoadCustomScript()
}

func (a *App) ExportLogs(content string) (bool, error) {
	filePath, err := wailsruntime.SaveFileDialog(a.ctx, wailsruntime.SaveDialogOptions{
		Title:           "Сохранить лог",
		DefaultFilename: "unbound_log.txt",
		Filters: []wailsruntime.FileFilter{
			{
				DisplayName: "Текстовые файлы (*.txt)",
				Pattern:     "*.txt",
			},
		},
	})
	if err != nil {
		return false, err
	}
	if filePath == "" {
		return false, nil // user cancelled
	}

	err = engine.WritePrivateFile(filePath, []byte(engine.SanitizeReportText(content)))
	if err != nil {
		return false, err
	}

	return true, nil
}

func (a *App) GetDNSStatus() (string, error) {
	return dnsStatus()
}

// RecoverDNS handles an interrupted operation even if the preference is
// already off. Normal changes must go through SaveSettings.
func (a *App) RecoverDNS() error {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	s, err := engine.GetSettings()
	if err != nil {
		return err
	}
	if s.SecureDNS {
		return errors.New("сначала отключите системный DNS в настройках")
	}
	release, err := engine.GetCoordinator().Acquire(engine.OpNetworkSettings, "dns-recovery", false)
	if err != nil {
		return err
	}
	defer release()
	defer a.health.reset()
	return appSetSecureDNS(false)
}

func (a *App) VerifyEngineAssets() engine.AssetVerificationResult {
	return engine.VerifyAssets()
}

// ──────────────────────────────────────────────────────────────────────────────
// QoA: Auto-reconnect
// ──────────────────────────────────────────────────────────────────────────────

func (a *App) resumeAutoReconnect() {
	if a.manager.GetStatus() != providers.StatusRunning {
		return
	}
	settings, err := engine.GetSettings()
	if err == nil && settings.AutoReconnect {
		a.startAutoReconnect()
	}
}

// A network probe cannot distinguish a crashed engine from a DNS, route or
// service outage. Only restart a confirmed exited process, never rotate profiles.
func (a *App) startAutoReconnect() {
	a.mu.Lock()
	if a.closing || a.autoTuneCancel != nil || a.profileChange {
		a.mu.Unlock()
		return
	}
	if a.autoReconnectCancel != nil {
		a.autoReconnectCancel()
	}
	ctx, cancel := context.WithCancel(a.ctx)
	a.autoReconnectCancel = cancel
	a.autoReconnectID++
	monitorID := a.autoReconnectID
	a.autoReconnectWG.Add(1)
	a.mu.Unlock()

	go func() {
		defer cancel()
		defer a.autoReconnectWG.Done()
		defer func() {
			a.mu.Lock()
			if a.autoReconnectID == monitorID {
				a.autoReconnectCancel = nil
			}
			a.mu.Unlock()
		}()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if a.recoverExitedProfile(ctx) {
					return
				}
			}
		}
	}()
}

// Returns true after an attempt or when this monitor has lost ownership.
func (a *App) recoverExitedProfile(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	if !a.profileChangeMu.TryLock() {
		return false
	}
	defer a.profileChangeMu.Unlock()
	a.mu.Lock()
	stop := a.closing || a.profileChange || a.autoTuneCancel != nil
	a.mu.Unlock()
	if stop || ctx.Err() != nil {
		return true
	}
	switch a.manager.GetStatus() {
	case providers.StatusStopped, providers.StatusError:
	default:
		return false
	}
	managed := a.GetAutoTuneVNextManagedStatus()
	if managed.Active || managed.State == "STATE_RESTORE_FAILED" {
		return true
	}
	release, err := engine.GetCoordinator().Acquire(engine.OpAutoReconnect, "same-profile", false)
	if err != nil {
		return false
	}
	defer release()
	restarted, err := a.manager.RestartExited(ctx)
	if err != nil {
		engine.GetLogger().Errorf("AutoReconnect", "Restart failed: %v", err)
		appRuntimeEventsEmit(a.ctx, "profile_error", "Не удалось перезапустить движок. Проверьте диагностику.")
	} else if restarted {
		appRuntimeEventsEmit(a.ctx, "notification", map[string]string{
			"type": "info", "title": "Движок перезапущен", "message": "После неожиданного завершения запущен тот же профиль.",
		})
	}
	a.TriggerTrayUpdate()
	return true
}

func (a *App) stopAutoReconnect() {
	a.mu.Lock()
	cancel := a.autoReconnectCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ──────────────────────────────────────────────────────────────────────────────
// QoA: Favorite profiles
// ──────────────────────────────────────────────────────────────────────────────

func (a *App) ToggleFavoriteProfile(profile string) ([]string, error) {
	return engine.ToggleFavorite(profile)
}

func (a *App) GetFavoriteProfiles() []string {
	s, err := engine.GetSettings()
	if err != nil || s.FavoriteProfiles == nil {
		return []string{}
	}
	return s.FavoriteProfiles
}

// ──────────────────────────────────────────────────────────────────────────────
// QoA: Diagnostic report
// ──────────────────────────────────────────────────────────────────────────────

func (a *App) GenerateDiagnosticReport() string {
	logger := engine.GetLogger()
	var report string
	report += "# UNBOUND Diagnostic Report\n"
	report += fmt.Sprintf("**Version**: %s\n", engine.Version)
	report += fmt.Sprintf("**OS**: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	report += fmt.Sprintf("**Date**: %s\n\n", time.Now().Format("2006-01-02 15:04:05"))

	// Engine status
	report += "## Engine Status\n"
	report += fmt.Sprintf("- Status: %s\n", string(a.manager.GetStatus()))
	report += fmt.Sprintf("- Privileges: %v\n", a.CheckPrivileges())
	report += fmt.Sprintf("- Системный DNS: %s\n\n", dnsStatusLabel())

	// Profiles
	report += "## Available Profiles\n"
	for _, name := range a.manager.GetEngineNames() {
		for _, p := range a.manager.GetProfiles(name) {
			report += fmt.Sprintf("- %s\n", p)
		}
	}
	report += "\n"

	report += "## Network environment (not proof of a conflict)\n"
	conflicts := a.CheckConflicts()
	if len(conflicts) == 0 {
		report += "- No known network tools detected\n"
	} else {
		for _, c := range conflicts {
			report += fmt.Sprintf("- %s\n", c)
		}
	}
	report += "\n"

	// Export never runs a second set of probes or disturbs active measurements.
	if state := a.GetDoctorRunState(""); state != nil && state.Status == "completed" && state.Result != nil {
		report += "## Last completed Doctor run (historical snapshot)\n" + state.Result.FormatMarkdownReport() + "\n"
	} else {
		report += "## Connectivity\nNo completed Doctor run. Open Diagnostics before exporting for network results.\n\n"
	}

	// Asset verification
	report += "## Asset Integrity\n"
	vr := engine.VerifyAssets()
	if vr.Verified {
		report += fmt.Sprintf("- %d files verified, all hashes match\n", vr.TotalFiles)
	} else {
		report += fmt.Sprintf("- ERROR: %s\n", vr.Error)
	}
	report += "\n"

	logger.Info("Diagnostic", "Report generated")
	return engine.SanitizeReportText(report)
}

// ──────────────────────────────────────────────────────────────────────────────
// QoA: Manual hostlist update
// ──────────────────────────────────────────────────────────────────────────────

func (a *App) UpdateHostlistsNow() (string, error) {
	return engine.UpdateHostlists(a.ctx)
}

// ──────────────────────────────────────────────────────────────────────────────
// Helpers
// ──────────────────────────────────────────────────────────────────────────────

func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}
