import { useState, useEffect, useCallback, useRef } from 'react';
import { UIX } from './components/icons';
import { PlatformTitlebar } from './components/shell/PlatformTitlebar';
import { AppNavigation, TabType } from './components/shell/AppNavigation';
import { MainControlView } from './components/views/MainControlView';
import { ProfilesView } from './components/views/ProfilesView';
import { BypassListsView } from './components/views/BypassListsView';
import { AppSettings, SettingsView } from './components/views/SettingsView';
import { LogJournalDrawer } from './components/terminal/LogJournalDrawer';
import { ModalHost } from './components/modals/ModalHost';

import { backendService } from './services/backend';
import { AutotuneCompletion, AutotuneProgressData, eventBus, windowService } from './services/window';
import { engine as WailsEngine, main as WailsMain } from '../wailsjs/go/models';

import { usePlatform } from './hooks/usePlatform';
import { useEngineController } from './hooks/useEngineController';
import { useEngineEvents } from './hooks/useEngineEvents';
import { useServiceHealth } from './hooks/useServiceHealth';
import { useLogJournal } from './hooks/useLogJournal';
import { useKeyboardShortcuts } from './hooks/useKeyboardShortcuts';
import { useHostlists } from './hooks/useHostlists';

const normalizeStartupProfileMode = (mode?: string) => {
  if (!mode || mode === 'Last Used' || mode === 'last_used') return 'Последний использованный';
  if (mode === 'AutoTune' || mode === 'autotune') return 'Автоподбор';
  return mode;
};

export default function App() {
  const searchParams = typeof window !== 'undefined' ? new URLSearchParams(window.location.search) : null;
  const paramTab = searchParams?.get('tab') as TabType | null;
  const paramTheme = searchParams?.get('theme');
  const paramStatus = searchParams?.get('status');

  const [activeTab, setActiveTab] = useState<TabType>(paramTab || 'main');
  const [theme, setThemeState] = useState<string>(() => paramTheme || localStorage.getItem('unbound-theme') || 'monolith');

  // Custom Domain Hooks
  const { platform, appVersion } = usePlatform();
  const engine = useEngineController(paramStatus === 'active' ? 'Running' : 'Stopped');
  const { state: engineState, actions: engineActions } = engine;

  const [managedVNextState, setManagedVNextState] = useState<WailsMain.AutoTuneVNextManagedStatus>(
    new WailsMain.AutoTuneVNextManagedStatus({ state: 'DIRECT', active: false, needs_revalidation: false })
  );
  const logJournal = useLogJournal(engineState.status, engineState.isScanning);
  const hostlistsEditor = useHostlists();
  const { state: hostlistState, actions: hostlistActions } = hostlistsEditor;

  // Toasts
  const [toasts, setToasts] = useState<Array<{ id: number; type: string; title: string; message: string }>>([]);
  const addToast = useCallback((toast: { id: number; type: string; title: string; message: string }) => {
    setToasts((prev) => {
      if (prev.some((t) => t.title === toast.title && t.message === toast.message)) return prev;
      return [...prev, toast];
    });
  }, []);
  const removeToast = useCallback((id: number) => {
    setToasts((prev) => prev.filter((t) => t.id !== id));
  }, []);

  const [isLuaOpen, setIsLuaOpen] = useState(false);

  // Security & Diagnostics Overlays
  const [privilegeError, setPrivilegeError] = useState<string>();
  const [privilegeDismissed, setPrivilegeDismissed] = useState(false);
  const [isDiagOpen, setIsDiagOpen] = useState<boolean>(false);
  const [diagResults, setDiagResults] = useState<WailsEngine.DiagnosticResult[]>([]);
  const [isDiagRunning] = useState<boolean>(false);
  const [doctorResult, setDoctorResult] = useState<WailsEngine.DoctorResult | null>(null);
  const [isDiscordCleanModalOpen, setIsDiscordCleanModalOpen] = useState(false);
  const [discordRunningProcs, setDiscordRunningProcs] = useState<string[]>([]);
  const [isStrategyLabOpen, setIsStrategyLabOpen] = useState(false);
  const [isAutoTuneVNextOpen, setIsAutoTuneVNextOpen] = useState(false);
  const [isAutoTuneVNextRunning, setIsAutoTuneVNextRunning] = useState(false);
  const serviceHealth = useServiceHealth(
    engineState.status,
    managedVNextState.active,
    engineState.isScanning || isAutoTuneVNextRunning || isDiagOpen || isStrategyLabOpen,
    managedVNextState.active
      ? `${managedVNextState.strategy_id}:${managedVNextState.target}:${managedVNextState.fingerprint}`
      : `${engineState.selectedEngine}:${engineState.selectedProfile}`
  );

  // Operations States
  const [isVerifyingAssets, setIsVerifyingAssets] = useState<boolean>(false);
  const [isGeneratingReport, setIsGeneratingReport] = useState<boolean>(false);
  const [isUpdatingHostlists, setIsUpdatingHostlists] = useState<boolean>(false);

  // Full Persisted Settings State (preserves all WailsEngine.Settings fields on save)
  const [settings, setSettings] = useState<AppSettings>({
    autoStart: false,
    startMinimized: false,
    autoStartProfile: false,
    defaultProfile: '',
    startupProfileMode: 'Последний использованный',
    gameFilter: true,
    autoUpdateEnabled: true,
    showLogs: true,
    enableTCPTimestamps: false,
    discordCacheAutoClean: false,
    secureDns: false,
    autoReconnect: false,
    favoriteProfiles: [],
    autoTuneTargets: [],
    diagnosticsMode: 'quick',
    autoUpdatePolicy: 'notify',
  });
  const [settingsLoaded, setSettingsLoaded] = useState(false);
  const [settingsBusy, setSettingsBusy] = useState(false);
  const [settingsError, setSettingsError] = useState('');
  const saving = useRef(false);
  const rawSettingsRef = useRef<Record<string, unknown>>({});

  const updateSettings = useCallback(async (action: React.SetStateAction<AppSettings>) => {
    if (!settingsLoaded || saving.current) return;
    saving.current = true;
    setSettingsBusy(true);
    setSettingsError('');
    try {
      const next = typeof action === 'function' ? action(settings) : action;
      const payload = { ...rawSettingsRef.current, ...next };
      await backendService.saveSettings(new WailsEngine.Settings(payload));
      rawSettingsRef.current = { ...payload, favoriteProfiles: rawSettingsRef.current.favoriteProfiles };
      setSettings((current) => ({ ...next, favoriteProfiles: current.favoriteProfiles }));
    } catch (error) {
      const message = `Настройки не сохранены: ${String(error)}`;
      setSettingsError(message);
      if (activeTab !== 'settings') addToast({ id: Date.now(), type: 'error', title: 'Ошибка сохранения', message });
    } finally {
      saving.current = false;
      setSettingsBusy(false);
    }
  }, [settingsLoaded, settings, addToast, activeTab]);

  // Theme sync
  useEffect(() => {
    const applyTheme = () => {
      let activeTheme = theme;
      if (theme === 'system') {
        const prefersDark =
          typeof window.matchMedia === 'function'
            ? window.matchMedia('(prefers-color-scheme: dark)').matches
            : true;
        activeTheme = prefersDark ? 'monolith' : 'paper';
      }
      const classes = Array.from(document.body.classList).filter((c) => c.startsWith('theme-'));
      classes.forEach((c) => document.body.classList.remove(c));
      document.body.classList.add(`theme-${activeTheme}`);
    };

    applyTheme();
    localStorage.setItem('unbound-theme', theme);

    if (theme === 'system' && typeof window.matchMedia === 'function') {
      const media = window.matchMedia('(prefers-color-scheme: dark)');
      if (typeof media.addEventListener === 'function') {
        media.addEventListener('change', applyTheme);
        return () => media.removeEventListener('change', applyTheme);
      }
    }
    return undefined;
  }, [theme]);

  const favoritesStateRef = useRef<{ loaded: boolean; list: string[] }>({
    loaded: false,
    list: [],
  });
  favoritesStateRef.current = {
    loaded: engineState.favoritesLoaded,
    list: engineState.favoriteProfiles,
  };

  // System Checks & Settings load
  useEffect(() => {
    let active = true;
    backendService
      .checkPrivileges()
      .then((hasPriv) => {
        if (!active) return;
        const message = platform === 'darwin' ? 'Требуются права root (sudo).' : 'Требуются права администратора.';
        setPrivilegeError((current) => current || (hasPriv ? '' : message));
      })
      .catch(() => {
        if (active) setPrivilegeError((current) => current || 'Не удалось проверить права доступа.');
      });
    return () => {
      active = false;
    };
  }, [platform]);

  useEffect(() => {
    let active = true;
    backendService
      .checkConflicts()
      .then((conflicts) => {
        if (!active || !conflicts?.length) return;
        addToast({
          id: Date.now(),
          type: 'info',
          title: 'Сетевое окружение',
          message: `${conflicts.join(', ')}. Это может повлиять на результаты проверки, но не означает конфликт.`,
        });
      })
      .catch(() => {});

    backendService
      .getSettings()
      .then((s: WailsEngine.Settings) => {
        if (!active) return;
        if (!s || typeof s !== 'object') throw new Error('Пустой ответ');
        const raw = s as unknown as Record<string, unknown>;
        const effectiveFavorites = favoritesStateRef.current.loaded
          ? favoritesStateRef.current.list
          : Array.isArray(s?.favoriteProfiles)
          ? s.favoriteProfiles
          : [];
        rawSettingsRef.current = { ...raw, favoriteProfiles: effectiveFavorites };
        setSettings({
          autoStart: Boolean(s?.autoStart),
          startMinimized: Boolean(s?.startMinimized),
          autoStartProfile: Boolean(s?.autoStartProfile),
          defaultProfile: s?.defaultProfile ?? '',
          startupProfileMode: normalizeStartupProfileMode(s?.startupProfileMode),
          gameFilter: s?.gameFilter !== undefined ? Boolean(s.gameFilter) : (raw.enableGameFilter !== undefined ? Boolean(raw.enableGameFilter) : false),
          autoUpdateEnabled: s?.autoUpdateEnabled !== undefined ? Boolean(s.autoUpdateEnabled) : true,
          showLogs: s?.showLogs !== undefined ? Boolean(s.showLogs) : true,
          enableTCPTimestamps: Boolean(s?.enableTCPTimestamps),
          discordCacheAutoClean: Boolean(s?.discordCacheAutoClean),
          secureDns: Boolean(s?.secureDns),
          autoReconnect: Boolean(s.autoReconnect),
          favoriteProfiles: effectiveFavorites,
          autoTuneTargets: Array.isArray(s?.autoTuneTargets) ? s.autoTuneTargets : [],
          diagnosticsMode: s?.diagnosticsMode ?? 'quick',
          autoUpdatePolicy: s?.autoUpdatePolicy ?? 'notify',
        });
        setSettingsLoaded(true);
      })
      .catch((error) => {
        if (active) setSettingsError(`Настройки не загружены. Запись отключена: ${String(error)}`);
      });

    return () => {
      active = false;
    };
  }, [addToast]);

  // Sync favoriteProfiles changes (including unstarring the last favorite -> []) into rawSettingsRef & settings
  useEffect(() => {
    if (engineState.favoritesLoaded) {
      rawSettingsRef.current = {
        ...rawSettingsRef.current,
        favoriteProfiles: engineState.favoriteProfiles,
      };
      setSettings((prev) =>
        prev.favoriteProfiles === engineState.favoriteProfiles
          ? prev
          : { ...prev, favoriteProfiles: engineState.favoriteProfiles }
      );
    }
  }, [engineState.favoritesLoaded, engineState.favoriteProfiles]);

  useEffect(() => {
    let mounted = true;
    const refresh = () =>
      Promise.resolve()
        .then(() => backendService.getAutoTuneVNextManagedStatus())
        .then((status) => {
          if (mounted && status) setManagedVNextState(status);
        })
        .catch(() => {});
    refresh();
    const interval = window.setInterval(refresh, 2000);
    return () => {
      mounted = false;
      window.clearInterval(interval);
    };
  }, []);

  // Stable Event Callbacks
  const handleAutotuneProgress = useCallback(
    (data: AutotuneProgressData) => {
      engineActions.setAutotuneProgress(data);
      if (data?.msg) {
        engineActions.setScanProgress(data.msg);
        logJournal.addScanLog(data.msg);
      }
    },
    [engineActions, logJournal]
  );

  const handleAutotuneComplete = useCallback(
    (data: AutotuneCompletion) => {
      engineActions.setIsScanning(false);
      if (data.success && data.profile) engineActions.setSelectedProfile(data.profile);
      const message = data.message || data.error || (data.profile ? `Запущен профиль: ${data.profile}` : 'Профиль не выбран');
      engineActions.setScanProgress(message);
      addToast({ id: Date.now(), type: data.success ? 'info' : 'error', title: 'Автоподбор', message });
    },
    [engineActions, addToast]
  );

  const handleProfileChanged = useCallback(
    (profile: string) => {
      if (!profile) return;
      engineActions.setProfiles((prev) => (prev.includes(profile) ? prev : [...prev, profile]));
      engineActions.setSelectedProfile(profile);
    },
    [engineActions]
  );

  const handleProfileError = useCallback(
    (msg: string) => {
      const errorText = msg || 'Не удалось восстановить профиль.';
      logJournal.addEngineLog(`[ERROR] ${errorText}`);
      addToast({
        id: Date.now() + Math.random(),
        type: 'error',
        title: 'Сбой восстановления профиля',
        message: errorText,
      });
    },
    [addToast, logJournal]
  );

  // Event Subscriptions (stabilized inside useEngineEvents)
  useEngineEvents({
    onStatusChange: engineActions.setStatus,
    onEnginesChange: engineActions.setEngines,
    onPrivilegeError: (message) => {
      setPrivilegeError(message || 'Не удалось проверить права доступа.');
      setPrivilegeDismissed(false);
    },
    onAddToast: addToast,
    onAutotuneStart: engineActions.setIsScanning,
    onAutotuneProgress: handleAutotuneProgress,
    onAutotuneLog: logJournal.addScanLog,
    onEngineLog: logJournal.addEngineLog,
    onAutotuneComplete: handleAutotuneComplete,
    onProfileChanged: handleProfileChanged,
    onProfileError: handleProfileError,
  });

  useEffect(
    () =>
      eventBus.onOpenAutoTuneVNext(() => {
        setActiveTab('main');
        setIsAutoTuneVNextOpen(true);
      }),
    []
  );

  const handleShortcutToggleLogs = useCallback(() => {
    if (!settings.showLogs) {
      updateSettings((prev) => ({ ...prev, showLogs: true }));
      logJournal.setIsExpanded(true);
    } else {
      logJournal.toggleExpanded();
    }
  }, [settings.showLogs, updateSettings, logJournal]);

  // Shortcuts Hook (Escape + Ctrl+J / Ctrl+` for Log Journal)
  useKeyboardShortcuts(
    useCallback(() => {
      setIsDiagOpen(false);
    }, []),
    handleShortcutToggleLogs
  );

  // Operation Handlers
  const handleVerifyAssets = async () => {
    setIsVerifyingAssets(true);
    try {
      const res = await backendService.verifyEngineAssets();
      if (res.verified) {
        addToast({
          id: Date.now(),
          type: 'success',
          title: 'Безопасность подтверждена',
          message: `Проверено ${res.totalFiles} файлов.`,
        });
      } else {
        addToast({
          id: Date.now(),
          type: 'error',
          title: 'Ошибка целостности',
          message: res.error || 'Файлы повреждены.',
        });
      }
    } catch (err: unknown) {
      const msg = err instanceof Error ? err.message : String(err);
      addToast({
        id: Date.now(),
        type: 'error',
        title: 'Ошибка проверки',
        message: msg || 'Не удалось выполнить проверку.',
      });
    } finally {
      setIsVerifyingAssets(false);
    }
  };

  const handleDiagnosticReport = async () => {
    setIsGeneratingReport(true);
    try {
      const report = await backendService.generateDiagnosticReport();
      if (await backendService.exportLogs(report)) {
        addToast({ id: Date.now(), type: 'success', title: 'Диагностический отчёт', message: 'Отчёт сохранён в файл.' });
      }
    } catch (err) {
      addToast({ id: Date.now(), type: 'error', title: 'Ошибка экспорта', message: String(err) });
    } finally {
      setIsGeneratingReport(false);
    }
  };

  const handleUpdateHostlists = async () => {
    setIsUpdatingHostlists(true);
    try {
      const result = await backendService.updateHostlistsNow();
      addToast({
        id: Date.now(),
        type: 'success',
        title: 'Списки проверены',
        message: result,
      });
    } catch (error) {
      addToast({ id: Date.now(), type: 'error', title: 'Ошибка обновления списков', message: String(error) });
    } finally {
      setIsUpdatingHostlists(false);
    }
  };

  // Opening Diagnostics launches ONE async StartDoctor('quick') inside DiagnosticsModal
  const handleOpenDiagnostics = useCallback(() => {
    setDoctorResult(null);
    setDiagResults([]);
    setIsDiagOpen(true);
  }, []);

  const executeDiscordClean = async (closeIfRunning: boolean) => {
    setIsDiscordCleanModalOpen(false);
    try {
      const res = await backendService.clearDiscordCache(closeIfRunning);
      if (res.status === 'RUNNING') {
        setDiscordRunningProcs(res.runningProcesses || []);
        setIsDiscordCleanModalOpen(true);
        return;
      }
      if (res && res.message) {
        const title =
          res.status === 'SUCCESS'
            ? 'Кэш очищен'
            : res.status === 'PARTIAL'
            ? 'Очищено частично'
            : 'Кэш Discord';
        windowService.showNotification(title, res.message);
      }
    } catch (err) {
      console.error('Clear discord cache error:', err);
      windowService.showNotification('Ошибка очистки', 'Не удалось очистить кэш Discord: ' + String(err));
    }
  };

  const handleStopEngine = async () => {
    try {
      await backendService.stopEngine();
      engineActions.setStatus('Stopped');
      windowService.showNotification('Успех', 'Движок обхода остановлен.');
    } catch {
      windowService.showNotification('Ошибка', 'Не удалось остановить движок.');
    }
  };

  useEffect(() => {
    if (toasts.length === 0) return;
    const timers = toasts.map((toast) => setTimeout(() => removeToast(toast.id), 5000));
    return () => timers.forEach((t) => clearTimeout(t));
  }, [toasts, removeToast]);

  const isManagedVNextActive = managedVNextState.active;
  const isConnected = engineState.status === 'Running' || isManagedVNextActive;
  const isConnecting = engineState.status === 'Starting';
  const disableMain = isConnecting || engineState.isScanning || isAutoTuneVNextRunning;

  const statusLedState =
    engineState.status === 'Error' && !isManagedVNextActive
      ? 'error'
      : isConnecting || engineState.isScanning
      ? 'connecting'
      : isConnected
      ? 'connected'
      : 'disconnected';

  return (
    <div
      className="flex flex-col h-screen w-screen relative app-drag select-none"
      style={{ background: 'var(--ui-panel)', color: 'var(--ui-text)' }}
    >
      {/* TOAST NOTIFICATIONS */}
      <div className="fixed top-4 right-4 z-[10000] flex flex-col gap-2 pointer-events-none app-no-drag">
        {toasts.map((toast) => (
          <div
            key={toast.id}
            className="pointer-events-auto p-3.5 min-w-[260px] max-w-[320px] rounded-xl border bg-[var(--ui-panel)] text-[var(--ui-text)] border-[var(--ui-border-strong)] shadow-lg"
          >
            <div className="flex items-start justify-between gap-3">
              <div className="flex-1">
                <div className="font-semibold text-sm mb-0.5">{toast.title}</div>
                <div className="text-xs text-[var(--ui-text-muted)] leading-snug">{toast.message}</div>
              </div>
              <button
                aria-label="Закрыть уведомление"
                onClick={() => removeToast(toast.id)}
                className="text-[var(--ui-text-muted)] hover:text-[var(--ui-text)] text-sm"
              >
                <UIX className="w-3.5 h-3.5" />
              </button>
            </div>
          </div>
        ))}
      </div>

      {/* PLATFORM AWARE TITLEBAR */}
      <PlatformTitlebar platform={platform} appVersion={appVersion} privilegeError={privilegeError} />

      {/* MAIN CONTAINER */}
      <div className="flex-1 flex flex-col min-h-0 app-no-drag overflow-y-auto p-4 space-y-4">
        {/* SEGMENTED NAVIGATION */}
        <AppNavigation
          activeTab={activeTab}
          onTabChange={(tab) => {
            setActiveTab(tab);
            if (tab === 'lists') {
              hostlistActions.handleOpenHostlistEditor();
            }
          }}
        />

        {/* VIEWS */}
        {activeTab === 'main' && (
          <MainControlView
            statusLedState={statusLedState}
            isConnected={isConnected}
            isConnecting={isConnecting}
            disableMain={disableMain}
            toggleConnection={engineActions.toggleConnection}
            selectedProfile={engineState.selectedProfile}
            setSelectedProfile={engineActions.setSelectedProfile}
            sortedProfiles={engineState.sortedProfiles}
            selectedEngine={engineState.selectedEngine}
            handleToggleFavorite={engineActions.handleToggleFavorite}
            favoriteProfiles={engineState.favoriteProfiles}
            openAutoTuneVNext={() => setIsAutoTuneVNextOpen(true)}
            vNextRunning={isAutoTuneVNextRunning}
            isScanning={engineState.isScanning}
            scanProgress={engineState.scanProgress}
            autotuneProgress={engineState.autotuneProgress}
            handleCancelAutoTune={engineActions.cancelAutoTune}
            serviceHealth={serviceHealth}
            onOpenDiagnostics={handleOpenDiagnostics}
            managedState={managedVNextState}
            revertManaged={() => backendService.revertAutoTuneVNext().then(setManagedVNextState)}
          />
        )}

        {activeTab === 'profiles' && (
          <ProfilesView
            sortedProfiles={engineState.sortedProfiles}
            selectedProfile={engineState.selectedProfile}
            setSelectedProfile={engineActions.setSelectedProfile}
            favoriteProfiles={engineState.favoriteProfiles}
            isConnected={isConnected}
            platform={platform}
            isBusy={disableMain}
            openLuaEditor={() => setIsLuaOpen(true)}
            openStrategyLab={platform === 'darwin' ? undefined : () => setIsStrategyLabOpen(true)}
          />
        )}

        {activeTab === 'lists' && (
          <BypassListsView
            selectedList={hostlistState.selectedList}
            hostlists={hostlistState.hostlists}
            handleSelectHostlist={hostlistActions.handleSelectHostlist}
            hostlistContent={hostlistState.hostlistContent}
            setHostlistContent={hostlistActions.setHostlistContent}
            handleSaveHostlist={hostlistActions.handleSaveHostlist}
            isSavingHostlist={hostlistState.isSavingHostlist}
          />
        )}

        {activeTab === 'settings' && (
          <SettingsView
            settings={settings}
            setSettings={updateSettings}
            platform={platform}
            settingsBusy={!settingsLoaded || settingsBusy}
            settingsError={settingsError}
            theme={theme}
            setThemeState={setThemeState}
            startupProfiles={engineState.sortedProfiles}
            handleRunDiagnostics={handleOpenDiagnostics}
            handleVerifyAssets={handleVerifyAssets}
            isVerifyingAssets={isVerifyingAssets}
            handleDiagnosticReport={handleDiagnosticReport}
            isGeneratingReport={isGeneratingReport}
            handleUpdateHostlists={handleUpdateHostlists}
            isUpdatingHostlists={isUpdatingHostlists}
            handleClearCache={() => executeDiscordClean(false)}
            handleStopEngine={handleStopEngine}
          />
        )}
      </div>

      {/* LOG JOURNAL DRAWER */}
      {settings.showLogs && (
        <LogJournalDrawer
          logs={logJournal.displayLogs}
          isExpanded={logJournal.isExpanded}
          onToggle={logJournal.toggleExpanded}
          onExportLogs={logJournal.exportLogs}
        />
      )}

      {/* MODALS HOST */}
      <ModalHost
        privilegeError={privilegeDismissed ? '' : privilegeError || ''}
        platform={platform}
        onClosePrivilegeModal={() => setPrivilegeDismissed(true)}
        isDiagOpen={isDiagOpen}
        isDiagRunning={isDiagRunning}
        diagResults={diagResults}
        onCloseDiagnosticsModal={() => setIsDiagOpen(false)}
        doctorResult={doctorResult}
        isDiscordCleanModalOpen={isDiscordCleanModalOpen}
        discordRunningProcs={discordRunningProcs}
        onCancelDiscordClean={() => setIsDiscordCleanModalOpen(false)}
        onConfirmDiscordClean={() => executeDiscordClean(true)}
        isStrategyLabOpen={isStrategyLabOpen}
        onCloseStrategyLab={() => setIsStrategyLabOpen(false)}
        isAutoTuneVNextOpen={isAutoTuneVNextOpen}
        onCloseAutoTuneVNext={() => setIsAutoTuneVNextOpen(false)}
        onLegacyAutoTune={engineState.selectedEngine ? engineActions.handleAutoTune : undefined}
        onAutoTuneVNextRunningChange={setIsAutoTuneVNextRunning}
        onSaveDiscoveredProfileSuccess={(name) => {
          addToast({
            id: Date.now(),
            type: 'success',
            title: 'Профиль сохранён',
            message: `Стратегия сохранена как «${name}»`,
          });
        }}
        isLuaOpen={isLuaOpen}
        onCloseLuaModal={() => setIsLuaOpen(false)}
        onLuaSaved={() => {
          setIsLuaOpen(false);
          addToast({
            id: Date.now(),
            type: 'success',
            title: 'Lua сохранён',
            message: 'Чтобы применить изменения, запустите Custom Profile на главной.',
          });
        }}
      />
    </div>
  );
}
