import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { version as packageVersion } from '../../package.json';
import { PlatformTitlebar } from '../components/shell/PlatformTitlebar';
import { AppNavigation } from '../components/shell/AppNavigation';
import { MainControlView } from '../components/views/MainControlView';
import { SettingsView, AppSettings } from '../components/views/SettingsView';
import { LogJournalDrawer } from '../components/terminal/LogJournalDrawer';
import { windowService } from '../services/window';

vi.mock('../services/window', () => ({
  windowService: {
    minimise: vi.fn(),
    toggleMaximise: vi.fn(),
    hideToTray: vi.fn(),
    quit: vi.fn(),
    showNotification: vi.fn(),
  },
  eventBus: {
    onStatusChanged: vi.fn(),
    onEnginesChanged: vi.fn(),
    onPrivilegeError: vi.fn(),
    onEngineError: vi.fn(),
    onProfileChanged: vi.fn(),
    onProfileError: vi.fn(),
    onNotification: vi.fn(),
    onAutotuneStart: vi.fn(),
    onAutotuneProgress: vi.fn(),
    onAutotuneLog: vi.fn(),
    onEngineLog: vi.fn(),
    onAutotuneComplete: vi.fn(),
    onAutoTuneVNextProgress: vi.fn().mockReturnValue(() => {}),
    onDoctorStart: vi.fn().mockReturnValue(() => {}),
    onDoctorProgress: vi.fn().mockReturnValue(() => {}),
    onDoctorComplete: vi.fn().mockReturnValue(() => {}),
    onDoctorCancelled: vi.fn().mockReturnValue(() => {}),
    onDoctorError: vi.fn().mockReturnValue(() => {}),
  },
}));

vi.mock('../services/backend', () => ({
  backendService: {
    exportLogs: vi.fn().mockResolvedValue(true),
    getSystemComponentState: vi.fn().mockResolvedValue({ components: [] }),
    getDNSStatus: vi.fn().mockResolvedValue('unmanaged'),
  },
}));

const createMockSettings = (overrides: Partial<AppSettings> = {}): AppSettings => ({
  autoStart: true,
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
  autoReconnect: true,
  favoriteProfiles: [],
  ...overrides,
});

describe('Extracted Components Unit Tests', () => {
  beforeEach(() => {
    vi.clearAllMocks();
  });

  describe('PlatformTitlebar', () => {
    it('renders macOS controls and calls hideToTray / minimise / toggleMaximise on click', () => {
      render(<PlatformTitlebar platform="darwin" appVersion="0.8.0" privilegeError="" />);
      expect(screen.getByText('ROOT')).toBeDefined();

      fireEvent.click(screen.getByTitle('Закрыть в трей'));
      expect(windowService.hideToTray).toHaveBeenCalledTimes(1);

      fireEvent.click(screen.getByTitle('Свернуть'));
      expect(windowService.minimise).toHaveBeenCalledTimes(1);

      fireEvent.click(screen.getByTitle('Развернуть / Восстановить'));
      expect(windowService.toggleMaximise).toHaveBeenCalledTimes(1);
    });

    it('triggers toggleMaximise on titlebar double-click', () => {
      const { container } = render(<PlatformTitlebar platform="darwin" appVersion="0.8.0" />);
      const titlebar = container.firstChild as HTMLElement;
      fireEvent.doubleClick(titlebar);
      expect(windowService.toggleMaximise).toHaveBeenCalled();
    });

    it('renders Windows titlebar with maximize button and triggers handlers', () => {
      render(<PlatformTitlebar platform="windows" appVersion="0.8.0" />);
      expect(screen.getByText('UNBOUND Refresh')).toBeDefined();

      fireEvent.click(screen.getByTitle('Свернуть'));
      expect(windowService.minimise).toHaveBeenCalledTimes(1);

      fireEvent.click(screen.getByTitle('Развернуть'));
      expect(windowService.toggleMaximise).toHaveBeenCalledTimes(1);

      fireEvent.click(screen.getByTitle('Закрыть'));
      expect(windowService.hideToTray).toHaveBeenCalledTimes(1);
    });

    it('calls windowService.quit() instead of hideToTray() on Linux close button click', () => {
      render(<PlatformTitlebar platform="linux" appVersion="0.8.0" />);
      expect(screen.getByText('UNBOUND')).toBeDefined();

      fireEvent.click(screen.getByTitle('Закрыть'));
      expect(windowService.quit).toHaveBeenCalledTimes(1);
      expect(windowService.hideToTray).not.toHaveBeenCalled();
    });

    it('shows the packaged version until the backend reports its version, alongside the privilege warning', () => {
      const { rerender } = render(
        <PlatformTitlebar platform="windows" appVersion="" privilegeError="Требуются права администратора." />
      );
      expect(screen.getByText(`v${packageVersion}`)).toBeDefined();
      expect(screen.getByText('NO ADMIN ⚠')).toBeDefined();
      expect(screen.queryByText(/^ADMIN$/)).toBeNull();

      rerender(<PlatformTitlebar platform="darwin" appVersion="" privilegeError="Требуются права root." />);
      expect(screen.getByText('NO ROOT ⚠')).toBeDefined();
      expect(screen.queryByText(/^ROOT$/)).toBeNull();
    });
  });

  describe('AppNavigation', () => {
    it('switches tabs and renders both full and compact labels without truncation dots', () => {
      const onTabChange = vi.fn();
      render(<AppNavigation activeTab="main" onTabChange={onTabChange} />);

      expect(screen.getAllByText('Главная').length).toBeGreaterThan(0);
      expect(screen.getByText('Профили')).toBeDefined();
      expect(screen.getByText('Списки обхода')).toBeDefined();
      expect(screen.getByText('Списки')).toBeDefined();
      expect(screen.getAllByText('Настройки').length).toBeGreaterThan(0);

      expect(screen.queryByText(/…/)).toBeNull();

      fireEvent.click(screen.getByText('Списки обхода'));
      expect(onTabChange).toHaveBeenCalledWith('lists');
    });

    it('triggers tab change when clicking compact tab label', () => {
      const onTabChange = vi.fn();
      render(<AppNavigation activeTab="main" onTabChange={onTabChange} />);

      fireEvent.click(screen.getByText('Списки'));
      expect(onTabChange).toHaveBeenCalledWith('lists');
    });
  });

  describe('MainControlView', () => {
    it('offers diagnostics in TLS details independently of the connection toggle', () => {
      const toggleConnection = vi.fn();
      const onOpenDiagnostics = vi.fn();
      render(
        <MainControlView
          statusLedState="connected"
          isConnected={true}
          isConnecting={false}
          disableMain={false}
          toggleConnection={toggleConnection}
          selectedProfile="discord_preset_1"
          setSelectedProfile={vi.fn()}
          sortedProfiles={['discord_preset_1']}
          selectedEngine="zapret"
          handleToggleFavorite={vi.fn()}
          favoriteProfiles={[]}
          openAutoTuneVNext={vi.fn()}
          vNextRunning={false}
          isScanning={false}
          scanProgress=""
          autotuneProgress={null}
          handleCancelAutoTune={vi.fn()}
          serviceHealth={{
            status: 'ok', checkedAt: 1700000000000, services: { Discord: 15 },
            serviceStatus: { Discord: 'ok' }, uncertain: false,
          }}
          onOpenDiagnostics={onOpenDiagnostics}
        />
      );

      const summary = screen.getByText('Проверки TLS');
      expect(summary.closest('details')?.open).toBe(false);
      fireEvent.click(summary);
      expect(summary.closest('details')?.open).toBe(true);
      expect(onOpenDiagnostics).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole('button', { name: 'Запустить диагностику' }));
      expect(onOpenDiagnostics).toHaveBeenCalledTimes(1);
      expect(toggleConnection).not.toHaveBeenCalled();

      const btn = screen.getByRole('button', { name: /Отключить/i });
      expect(btn).toBeDefined();
      fireEvent.click(btn);
      expect(toggleConnection).toHaveBeenCalledTimes(1);
    });

    it('renders connect state when disconnected', () => {
      render(
        <MainControlView
          statusLedState="disconnected"
          isConnected={false}
          isConnecting={false}
          disableMain={false}
          toggleConnection={vi.fn()}
          selectedProfile="discord_preset_1"
          setSelectedProfile={vi.fn()}
          sortedProfiles={['discord_preset_1']}
          selectedEngine="zapret"
          handleToggleFavorite={vi.fn()}
          favoriteProfiles={[]}
          openAutoTuneVNext={vi.fn()}
          vNextRunning={false}
          isScanning={false}
          scanProgress=""
          autotuneProgress={null}
          handleCancelAutoTune={vi.fn()}
          serviceHealth={{ status: 'stopped', checkedAt: 0, services: {}, serviceStatus: {}, uncertain: false }}
          onOpenDiagnostics={vi.fn()}
        />
      );

      expect(screen.getByRole('button', { name: /Подключить/i })).toBeDefined();
      expect(screen.getByText('Автоподбор стратегии')).toBeDefined();
    });
  });

  describe('LogJournalDrawer', () => {
    it('renders compact collapsed footer bar when isExpanded is false and toggles on click', () => {
      const onToggle = vi.fn();
      const { container } = render(
        <LogJournalDrawer
          logs={['[INFO] First line', '[INFO] Latest line']}
          isExpanded={false}
          onToggle={onToggle}
          onExportLogs={vi.fn()}
        />
      );

      expect(screen.getByText('Журнал (2)')).toBeDefined();
      expect(screen.getByText(/Latest line/)).toBeDefined();
      expect(screen.getByText('Ctrl+J')).toBeDefined();
      expect(container.innerHTML).not.toContain('#090b0e');
      expect(container.innerHTML).not.toContain('--ui-surface)');

      fireEvent.click(screen.getByRole('button', { name: /Развернуть журнал/i }));
      expect(onToggle).toHaveBeenCalledTimes(1);
    });

    it('renders log lines, theme variables, and handles export button when expanded', () => {
      const onExport = vi.fn();
      const onToggle = vi.fn();
      const { container } = render(
        <LogJournalDrawer
          logs={['Test log entry']}
          isExpanded={true}
          onToggle={onToggle}
          onExportLogs={onExport}
        />
      );

      expect(screen.getByText('Test log entry')).toBeDefined();
      expect(container.innerHTML).not.toContain('#090b0e');
      expect(container.innerHTML).not.toContain('#101318');
      expect(container.innerHTML).not.toContain('var(--ui-surface)');

      fireEvent.click(screen.getByRole('button', { name: /Сохранить/i }));
      expect(onExport).toHaveBeenCalledTimes(1);

      fireEvent.click(screen.getByRole('button', { name: /Свернуть журнал/i }));
      expect(onToggle).toHaveBeenCalledTimes(1);
    });
  });

  describe('SettingsView controls & parity', () => {
    it('contains cross-platform startMinimized label and links to autoStart', () => {
      const { container } = render(
        <SettingsView
          settings={createMockSettings({ autoStart: true })}
          setSettings={vi.fn()}
          theme="monolith"
          setThemeState={vi.fn()}
          startupProfiles={['Recommended']}
          handleRunDiagnostics={vi.fn()}
          handleVerifyAssets={vi.fn()}
          isVerifyingAssets={false}
          handleDiagnosticReport={vi.fn()}
          isGeneratingReport={false}
          handleUpdateHostlists={vi.fn()}
          isUpdatingHostlists={false}
          handleClearCache={vi.fn()}
          handleStopEngine={vi.fn()}
        />
      );

      const checkboxes = container.querySelectorAll('[role="checkbox"]#startMinimized');
      expect(checkboxes.length).toBe(1);
      expect(checkboxes[0].getAttribute('aria-disabled')).toBe('false');
      expect(screen.queryByText(/автозапуске Windows/i)).toBeNull();
    });

    it('disables startMinimized when autoStart is false', () => {
      const { container } = render(
        <SettingsView
          settings={createMockSettings({ autoStart: false, startMinimized: true })}
          setSettings={vi.fn()}
          theme="monolith"
          setThemeState={vi.fn()}
          startupProfiles={['Recommended']}
          handleRunDiagnostics={vi.fn()}
          handleVerifyAssets={vi.fn()}
          isVerifyingAssets={false}
          handleDiagnosticReport={vi.fn()}
          isGeneratingReport={false}
          handleUpdateHostlists={vi.fn()}
          isUpdatingHostlists={false}
          handleClearCache={vi.fn()}
          handleStopEngine={vi.fn()}
        />
      );
      const checkboxes = container.querySelectorAll('[role="checkbox"]#startMinimized');
      expect(checkboxes.length).toBe(1);
      expect(checkboxes[0].getAttribute('aria-disabled')).toBe('true');
    });

    it('exposes only effective system controls and the system theme', () => {
      const setSettings = vi.fn();
      const setThemeState = vi.fn();
      const { container } = render(
        <SettingsView
          settings={createMockSettings()}
          setSettings={setSettings}
          theme="system"
          setThemeState={setThemeState}
          startupProfiles={['Recommended']}
          handleRunDiagnostics={vi.fn()}
          handleVerifyAssets={vi.fn()}
          isVerifyingAssets={false}
          handleDiagnosticReport={vi.fn()}
          isGeneratingReport={false}
          handleUpdateHostlists={vi.fn()}
          isUpdatingHostlists={false}
          handleClearCache={vi.fn()}
          handleStopEngine={vi.fn()}
        />
      );

      const ids = [
        'showLogs',
        'autoReconnect',
        'secureDns',
        'enableTCPTimestamps',
        'discordCacheAutoClean',
      ];
      for (const id of ids) {
        const el = container.querySelector(`[role="checkbox"]#${id}`) as HTMLElement;
        expect(el).not.toBeNull();
        fireEvent.click(el);
      }
      expect(setSettings).toHaveBeenCalledTimes(ids.length);
      expect(container.querySelector('#gameFilter, #autoUpdateEnabled')).toBeNull();
      expect(screen.getByText('Системный DNS 1.1.1.1')).toBeDefined();
      expect(screen.getByText(/без DoH/i)).toBeDefined();
      expect(screen.getByText('System (Авто)')).toBeDefined();
    });
  });
});
