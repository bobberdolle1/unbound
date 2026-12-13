import { describe, it, expect, vi, beforeEach } from 'vitest';
import { act, render, screen, fireEvent, waitFor } from '@testing-library/react';
import App from '../App';
import { backendService } from '../services/backend';

// Setup Mock LocalStorage
const localStorageMock = (() => {
  let store: Record<string, string> = {};
  return {
    getItem: (key: string) => store[key] || null,
    setItem: (key: string, value: string) => {
      store[key] = value.toString();
    },
    removeItem: (key: string) => {
      delete store[key];
    },
    clear: () => {
      store = {};
    },
  };
})();

Object.defineProperty(window, 'localStorage', {
  value: localStorageMock,
});

const eventSubscribers: Record<string, Array<(...args: unknown[]) => void>> = {};

beforeEach(() => {
  vi.restoreAllMocks();
  localStorage.clear();
  document.body.className = '';
  Object.keys(eventSubscribers).forEach((k) => delete eventSubscribers[k]);

  (window as unknown as { go: unknown }).go = {
    main: {
      App: {
        GetAppVersion: vi.fn().mockResolvedValue('0.8.0'),
        GetOSPlatform: vi.fn().mockResolvedValue('darwin'),
        CheckPrivileges: vi.fn().mockResolvedValue(true),
        GetEngineNames: vi.fn().mockResolvedValue(['zapret', 'byedpi']),
        GetProfiles: vi.fn().mockResolvedValue(['discord_preset_1', 'youtube_preset_2']),
        GetFavoriteProfiles: vi.fn().mockResolvedValue(['discord_preset_1']),
        ToggleFavoriteProfile: vi.fn().mockResolvedValue([]),
        GetBypassLists: vi.fn().mockResolvedValue(['general.txt', 'youtube.txt']),
        GetSettings: vi.fn().mockResolvedValue({
          autoStart: false,
          startMinimized: false,
          autoStartProfile: true,
          defaultProfile: 'discord_preset_1',
          startupProfileMode: 'Last Used',
          gameFilter: true,
          autoUpdateEnabled: false,
          showLogs: true,
          enableTCPTimestamps: true,
          discordCacheAutoClean: true,
          secureDns: true,
          favoriteProfiles: ['discord_preset_1'],
          autoReconnect: false,
          autoTuneTargets: ['https://www.youtube.com', 'https://discord.com'],
          diagnosticsMode: 'extended',
          autoUpdatePolicy: 'manual',
        }),
        SaveSettings: vi.fn().mockResolvedValue(null),
        GetAutoTuneVNextManagedStatus: vi
          .fn()
          .mockResolvedValue({ state: 'DIRECT', active: false, needs_revalidation: false }),
        GetLogs: vi.fn().mockResolvedValue(['[STDOUT] Engine initialised']),
        GetLivePing: vi.fn().mockResolvedValue({
          active: true, status: 'partial', checkedAt: Date.now(), uncertain: true,
          services: { Discord: 18 }, serviceStatus: { Discord: 'ok', YouTube: 'DNS_FAILURE' },
        }),
        StartEngine: vi.fn().mockResolvedValue(null),
        StopEngine: vi.fn().mockResolvedValue(null),
        HideWindowToTray: vi.fn().mockResolvedValue(null),
        QuitApp: vi.fn().mockResolvedValue(null),
        RunDiagnostics: vi
          .fn()
          .mockResolvedValue([{ Component: 'Driver', Status: 'OK', Details: 'No errors', IsError: false }]),
        ReadBypassList: vi.fn().mockResolvedValue('example.com\ndiscord.com'),
        SaveBypassList: vi.fn().mockResolvedValue(null),
        LoadCustomScript: vi.fn().mockResolvedValue('-- Lua script'),
        SaveCustomScript: vi.fn().mockResolvedValue(null),
        CheckConflicts: vi.fn().mockResolvedValue([]),
        GetSystemComponentState: vi.fn().mockResolvedValue({ components: [] }),
        GetDNSStatus: vi.fn().mockResolvedValue('managed'),
        RunDoctor: vi.fn().mockResolvedValue({ groups: [] }),
        StartDoctor: vi.fn().mockResolvedValue({
          runId: 'doc_1',
          mode: 'quick',
          total: 16,
          startedAt: '2026-11-18T00:00:00Z',
        }),
      },
    },
  };

  (window as unknown as { runtime: unknown }).runtime = {
    WindowMinimise: vi.fn(),
    WindowToggleMaximise: vi.fn(),
    EventsOnMultiple: vi.fn().mockImplementation((eventName: string, cb: (...args: unknown[]) => void) => {
      eventSubscribers[eventName] = eventSubscribers[eventName] || [];
      eventSubscribers[eventName].push(cb);
      return () => {};
    }),
  };
});

describe('UNBOUND App Main Integration Tests', () => {
  describe('Platform-aware titlebar', () => {
    it.each(['windows', 'darwin'])('keeps the %s privilege warning after dismissal', async (platform) => {
      vi.spyOn(backendService, 'getOSPlatform').mockResolvedValue(platform);
      vi.spyOn(backendService, 'checkPrivileges').mockResolvedValue(false);
      render(<App />);
      const badge = platform === 'windows' ? 'ADMIN' : 'ROOT';
      fireEvent.click(await screen.findByRole('button', { name: 'Понятно' }));
      expect(screen.queryByText('Понятно')).toBeNull();
      expect(screen.getByText(`NO ${badge} ⚠`)).toBeDefined();
      expect(screen.queryByText(badge)).toBeNull();
      act(() => eventSubscribers.privilege_error.forEach((cb) => cb('Повторная ошибка доступа')));
      expect(screen.getByText('Повторная ошибка доступа')).toBeDefined();
    });

    it('renders macOS traffic lights when platform is darwin', async () => {
      (window as any).go.main.App.GetOSPlatform.mockResolvedValue('darwin');
      render(<App />);

      await waitFor(() => {
        expect(screen.getByTitle('Закрыть в трей')).toBeDefined();
        expect(screen.getByTitle('Свернуть')).toBeDefined();
        expect(screen.getByText('ROOT')).toBeDefined();
      });
    });

    it('renders Windows window controls when platform is windows', async () => {
      (window as any).go.main.App.GetOSPlatform.mockResolvedValue('windows');
      render(<App />);

      await waitFor(() => {
        expect(screen.getByText('UNBOUND Refresh')).toBeDefined();
        expect(screen.getByTitle('Свернуть')).toBeDefined();
        expect(screen.getByTitle('Закрыть')).toBeDefined();
      });
    });

    it('renders Linux neutral titlebar and quits cleanly on close', async () => {
      (window as any).go.main.App.GetOSPlatform.mockResolvedValue('linux');
      render(<App />);

      await waitFor(() => {
        expect(screen.getByText('UNBOUND')).toBeDefined();
        expect(screen.getByTitle('Свернуть')).toBeDefined();
        expect(screen.getByTitle('Закрыть')).toBeDefined();
      });

      fireEvent.click(screen.getByTitle('Закрыть'));
      expect((window as any).go.main.App.QuitApp).toHaveBeenCalledTimes(1);
      expect((window as any).go.main.App.HideWindowToTray).not.toHaveBeenCalled();
    });
  });

  describe('Tab switching and Segmented Navigation', () => {
    it('switches between Main, Profiles, Bypass Lists, and Settings tabs', async () => {
      render(<App />);

      await waitFor(() => {
        expect(screen.getByRole('button', { name: /Подключить/i })).toBeDefined();
      });

      fireEvent.click(screen.getByRole('button', { name: 'Профили' }));
      await waitFor(() => {
        expect(screen.getByText(/Управление профилями обхода/i)).toBeDefined();
      });

      fireEvent.click(screen.getByRole('button', { name: /Списки обхода/i }));
      await waitFor(() => {
        expect(screen.getByText(/Сохранить список/i)).toBeDefined();
      });

      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      await waitFor(() => {
        expect(screen.getByText(/Параметры системы/i)).toBeDefined();
      });
    });
  });

  describe('Windows Lua editor', () => {
    async function openEditor(initial: string) {
      vi.spyOn(backendService, 'getOSPlatform').mockResolvedValue('windows');
      vi.spyOn(backendService, 'getProfiles').mockResolvedValue(['Recommended (hostfakesplit)', 'Custom Profile']);
      vi.spyOn(backendService, 'loadCustomScript').mockResolvedValue(initial);
      render(<App />);
      fireEvent.click(screen.getByRole('button', { name: 'Профили' }));
      fireEvent.click(await screen.findByRole('button', { name: /Конструктор Lua/i }));
      await screen.findByRole('button', { name: 'Параметры' });
    }

    it('saves the preview without switching strategy and applies only on explicit start', async () => {
      const save = vi.spyOn(backendService, 'saveCustomScript');
      const start = vi.spyOn(backendService, 'startEngine');
      await openEditor('');
      fireEvent.change(screen.getByLabelText('Дополнительный пакет'), { target: { value: 'fake_default_tls' } });
      fireEvent.change(screen.getByLabelText('Изменение дополнительного пакета'), { target: { value: 'badsum' } });
      fireEvent.change(screen.getByRole('slider'), { target: { value: '4' } });
      fireEvent.click(screen.getByText('Код Lua'));
      const preview = screen.getByLabelText<HTMLTextAreaElement>('Исходный код Lua').value;
      fireEvent.click(screen.getByRole('button', { name: 'Сохранить' }));
      await screen.findByText('Lua сохранён');
      expect(save).toHaveBeenCalledWith(preview);
      expect(start).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole('button', { name: 'Главная' }));
      const selector = screen.getByRole('combobox');
      expect(selector.textContent).toContain('Recommended');
      fireEvent.click(selector);
      fireEvent.click(screen.getByText('Custom Profile'));
      fireEvent.click(screen.getByRole('button', { name: 'Подключить' }));
      await waitFor(() => expect(start).toHaveBeenCalledWith('zapret', 'Custom Profile'));
    });

    it('preserves manual edits through tab changes, syntax errors and accidental dismissal', async () => {
      const save = vi.spyOn(backendService, 'saveCustomScript').mockRejectedValueOnce('Ошибка синтаксиса, строка 1');
      await openEditor('-- Params: fakeBlob=fake_default_tls, pos=1, fool=none, ttl=0\nreturn 7');
      fireEvent.change(screen.getByLabelText('Исходный код Lua'), { target: { value: 'function bad(' } });
      fireEvent.click(screen.getByText('Параметры'));
      expect(screen.getByText('Заменить черновик шаблоном')).toBeDefined();
      fireEvent.click(screen.getByText('Код Lua'));
      fireEvent.click(screen.getByRole('button', { name: 'Сохранить' }));
      await screen.findByText('Ошибка синтаксиса, строка 1');
      fireEvent.click(screen.getByRole('button', { name: 'Отмена' }));
      fireEvent.click(screen.getByRole('button', { name: 'Вернуться' }));
      expect(screen.getByLabelText<HTMLTextAreaElement>('Исходный код Lua').value).toBe('function bad(');
      expect(save).toHaveBeenCalledTimes(1);
      expect(screen.queryByText('Lua сохранён')).toBeNull();
    });
  });

  describe('Status states & Connect/Disconnect actions', () => {
    it('keeps connection controls available when network tools are detected', async () => {
      vi.spyOn(backendService, 'checkConflicts').mockResolvedValue(['xray.exe', 'happ.exe', 'winws.exe']);
      const start = vi.spyOn(backendService, 'startEngine');
      const stop = vi.spyOn(backendService, 'stopEngine');
      render(<App />);
      expect(await screen.findByText(/xray.exe, happ.exe, winws.exe/)).toBeDefined();
      expect(screen.queryByRole('dialog')).toBeNull();
      expect(screen.queryByText(/Завершить все|Завершить DPI/)).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Подключить' }));
      await waitFor(() => expect(start).toHaveBeenCalledTimes(1));
      expect(stop).not.toHaveBeenCalled();
    });

    it('reports a healthy route without selecting or starting another profile', async () => {
      const start = vi.spyOn(backendService, 'startEngine');
      render(<App />);
      const current = await screen.findByText('discord_preset_1', { selector: 'strong' });
      act(() => {
        eventSubscribers.autotune_complete.forEach((cb) => cb({ success: true, message: 'Смена профиля не требуется' }));
      });
      expect(screen.getByText('Смена профиля не требуется')).toBeDefined();
      expect(screen.getByText('discord_preset_1', { selector: 'strong' })).toBe(current);
      expect(start).not.toHaveBeenCalled();
    });

    it('keeps an active engine on a partial outage and opens Doctor from the main view', async () => {
      const doctor = vi.spyOn(backendService, 'startDoctor');
      render(<App />);
      await screen.findByText('discord_preset_1', { selector: 'strong' });
      act(() => eventSubscribers.status_changed.forEach((cb) => cb('Running')));
      fireEvent.click(await screen.findByText('Проверки TLS'));
      expect(await screen.findByText('Ошибка DNS')).toBeDefined();
      expect(screen.getByText('1/2')).toBeDefined();
      act(() => eventSubscribers.engine_error.forEach((cb) => cb('Не удалось остановить движок')));
      expect(screen.getByRole('button', { name: 'Отключить' })).toBeDefined();
      fireEvent.click(screen.getByRole('button', { name: 'Запустить диагностику' }));
      await waitFor(() => expect(doctor).toHaveBeenCalledTimes(1));
      expect(doctor).toHaveBeenCalledWith('quick');
    });

    it('handles connect and disconnect action clicks', async () => {
      render(<App />);

      await waitFor(() => {
        expect(screen.getByText('Движок остановлен')).toBeDefined();
      });

      const connectBtn = screen.getByRole('button', { name: /Подключить/i });
      fireEvent.click(connectBtn);

      await waitFor(() => {
        expect((window as any).go.main.App.StartEngine).toHaveBeenCalled();
      });
    });
  });

  describe('Themes switching & Settings preservation', () => {
    it('applies selected theme class to document body', async () => {
      render(<App />);

      await waitFor(() => {
        expect(document.body.classList.contains('theme-monolith')).toBe(true);
      });
    });

    it('preserves all persisted Settings fields without overwriting unseen fields with zero values', async () => {
      render(<App />);

      await waitFor(() => {
        expect((window as any).go.main.App.GetSettings).toHaveBeenCalled();
      });

      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      await screen.findByText(/Параметры системы/i);

      const autoStartCheckbox = document.querySelector('[role="checkbox"]#autoStart') as HTMLElement;
      fireEvent.click(autoStartCheckbox);

      await waitFor(() => {
        expect((window as any).go.main.App.SaveSettings).toHaveBeenCalledTimes(1);
      });

      const saved = (window as any).go.main.App.SaveSettings.mock.calls[0][0];
      expect(saved.autoStart).toBe(true);
      expect(saved.autoTuneTargets).toEqual(['https://www.youtube.com', 'https://discord.com']);
      expect(saved.diagnosticsMode).toBe('extended');
      expect(saved.autoUpdatePolicy).toBe('manual');
      expect(saved.secureDns).toBe(true);
      expect(saved.gameFilter).toBe(true);
      expect(saved.autoReconnect).toBe(false);
      expect(saved.discordCacheAutoClean).toBe(true);
      expect(saved.enableTCPTimestamps).toBe(true);
      expect(saved.showLogs).toBe(true);
      expect(saved.autoUpdateEnabled).toBe(false);
      expect(saved.defaultProfile).toBe('discord_preset_1');
    });

    it('keeps the previous system setting after a refused change and allows retry', async () => {
      const save = vi.spyOn(backendService, 'saveSettings').mockRejectedValueOnce('access denied').mockResolvedValue(undefined);
      render(<App />);
      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      const toggle = await screen.findByRole('checkbox', { name: /^Автозапуск/ });
      await waitFor(() => expect(toggle.getAttribute('aria-disabled')).toBe('false'));
      fireEvent.click(toggle);
      expect((await screen.findByText(/Настройки не сохранены: access denied/)).getAttribute('role')).toBe('alert');
      expect(toggle.getAttribute('aria-checked')).toBe('false');
      fireEvent.click(toggle);
      await waitFor(() => expect(toggle.getAttribute('aria-checked')).toBe('true'));
      expect(save).toHaveBeenCalledTimes(2);
      expect(screen.queryByText('Временные метки TCP')).toBeNull();
    });

    it('does not save defaults after settings read failure, including via shortcuts', async () => {
      vi.spyOn(backendService, 'getSettings').mockRejectedValue(new Error('broken settings'));
      const save = vi.spyOn(backendService, 'saveSettings');
      render(<App />);
      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      await screen.findByText(/Запись отключена/);
      const toggle = screen.getByRole('checkbox', { name: /^Автозапуск/ });
      expect(toggle.getAttribute('aria-disabled')).toBe('true');
      fireEvent.click(toggle);
      fireEvent.keyDown(window, { key: 'j', ctrlKey: true });
      expect(save).not.toHaveBeenCalled();
    });

    it('offers DNS recovery when the process stopped after saving a journal', async () => {
      const saved = await backendService.getSettings();
      saved.secureDns = false;
      vi.spyOn(backendService, 'getSettings').mockResolvedValue(saved);
      const status = vi.spyOn(backendService, 'getDNSStatus').mockResolvedValue('pending');
      const recover = vi.spyOn(backendService, 'recoverDNS').mockImplementation(async () => { status.mockResolvedValue('unmanaged'); });
      render(<App />);
      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      fireEvent.click(await screen.findByRole('button', { name: 'Восстановить прежний DNS' }));
      await waitFor(() => expect(screen.queryByText('Восстановить прежний DNS')).toBeNull());
      expect(recover).toHaveBeenCalledTimes(1);
    });

    it('does not resurrect the last favoriteProfile when unstarred before saving settings', async () => {
      render(<App />);

      const unstarBtn = await screen.findByTitle('Удалить из избранного');
      fireEvent.click(unstarBtn);

      await waitFor(() => {
        expect((window as any).go.main.App.ToggleFavoriteProfile).toHaveBeenCalledWith('discord_preset_1');
      });

      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      await screen.findByText(/Параметры системы/i);
      fireEvent.click(document.querySelector('[role="checkbox"]#autoStart') as HTMLElement);

      await waitFor(() => {
        expect((window as any).go.main.App.SaveSettings).toHaveBeenCalledTimes(1);
      });

      const saved = (window as any).go.main.App.SaveSettings.mock.calls[0][0];
      expect(saved.favoriteProfiles).toEqual([]);
    });
  });

  describe('LogJournalDrawer & Backend Events', () => {
    it('renders collapsed log footer bar and toggles expansion via Ctrl+J, including when showLogs starts false', async () => {
      render(<App />);

      await waitFor(() => {
        expect(screen.getByText(/Журнал \(0\)/)).toBeDefined();
      });

      fireEvent.keyDown(window, { key: 'j', ctrlKey: true });
      await waitFor(() => {
        expect(screen.getByText(/Системный журнал L3\/L4 \(0\)/)).toBeDefined();
      });

      fireEvent.keyDown(window, { key: '`', code: 'Backquote', ctrlKey: true });
      await waitFor(() => {
        expect(screen.queryByText(/Системный журнал L3\/L4/)).toBeNull();
        expect(screen.getByText(/Журнал \(0\)/)).toBeDefined();
      });

      // Disable showLogs in Settings, then press Ctrl+J -> re-enables showLogs and expands drawer
      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      await screen.findByText(/Параметры системы/i);
      fireEvent.click(document.querySelector('[role="checkbox"]#showLogs') as HTMLElement);
      await waitFor(() => {
        expect(screen.queryByText(/Журнал \(0\)/)).toBeNull();
      });

      fireEvent.keyDown(window, { key: 'j', ctrlKey: true });
      await waitFor(() => {
        expect(screen.getByText(/Системный журнал L3\/L4 \(0\)/)).toBeDefined();
      });
    });

    it('updates UI on profile_changed and displays toast on profile_error', async () => {
      render(<App />);
      await waitFor(() => {
        expect(screen.getByText('Движок остановлен')).toBeDefined();
      });

      await act(async () => {
        eventSubscribers['profile_changed']?.forEach((cb) => cb('auto_switched_profile'));
        eventSubscribers['profile_error']?.forEach((cb) => cb('Не удалось перезапустить движок'));
      });

      expect(screen.getAllByText('auto_switched_profile').length).toBeGreaterThan(0);
      expect(screen.getByText('Сбой восстановления профиля')).toBeDefined();
      expect(screen.getAllByText(/Не удалось перезапустить движок/).length).toBeGreaterThanOrEqual(2);
    });
  });

  describe('Modals Host', () => {
    it('opens diagnostics modal with single async StartDoctor call and closes cleanly', async () => {
      render(<App />);

      fireEvent.click(screen.getByRole('button', { name: /Настройки/i }));
      const diagBtn = await screen.findByRole('button', { name: /Диагностика/i });
      fireEvent.click(diagBtn);

      await waitFor(() => {
        expect(screen.getByText(/Проверка системы/i)).toBeDefined();
        expect((window as any).go.main.App.StartDoctor).toHaveBeenCalledTimes(1);
        expect((window as any).go.main.App.StartDoctor).toHaveBeenCalledWith('quick');
      });
      expect((window as any).go.main.App.RunDoctor).not.toHaveBeenCalled();

      const closeBtn = screen.getByRole('button', { name: /^Закрыть$/ });
      fireEvent.click(closeBtn);

      await waitFor(() => {
        expect(screen.queryByText(/Проверка системы/i)).toBeNull();
      });
    });
  });
});
