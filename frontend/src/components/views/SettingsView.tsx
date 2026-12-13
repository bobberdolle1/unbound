import React from 'react';
import { UICheckbox } from '../UICheckbox';
import { UISelect } from '../UISelect';
import { UIGear, UIShield, UITerminal, UIX } from '../icons';
import { backendService } from '../../services/backend';
import { windowService } from '../../services/window';
import { engine } from '../../../wailsjs/go/models';
import { cn } from '../../lib/cn';

export interface AppSettings {
  autoStart: boolean;
  startMinimized: boolean;
  autoStartProfile: boolean;
  defaultProfile: string;
  startupProfileMode: string;
  gameFilter: boolean;
  autoUpdateEnabled: boolean;
  showLogs: boolean;
  enableTCPTimestamps: boolean;
  discordCacheAutoClean: boolean;
  secureDns: boolean;
  autoReconnect: boolean;
  favoriteProfiles: string[];
  autoTuneTargets?: string[];
  diagnosticsMode?: string;
  autoUpdatePolicy?: string;
}

interface SettingsViewProps {
  platform?: string;
  settingsBusy?: boolean;
  settingsError?: string;
  settings: AppSettings;
  setSettings: React.Dispatch<React.SetStateAction<AppSettings>>;
  theme: string;
  setThemeState: (theme: string) => void;
  startupProfiles: string[];
  handleRunDiagnostics: () => void;
  handleVerifyAssets: () => void;
  isVerifyingAssets: boolean;
  handleDiagnosticReport: () => void;
  isGeneratingReport: boolean;
  handleUpdateHostlists: () => void;
  isUpdatingHostlists: boolean;
  handleClearCache: () => void;
  handleStopEngine: () => void;
}

const THEME_LABELS: Record<string, string> = {
  system: 'System (Авто)',
  monolith: 'Monolith (Dark)',
  paper: 'Paper (Warm Light)',
  graphite: 'Graphite (Steel Dark)',
};

const LABEL_TO_THEME: Record<string, string> = {
  'System (Авто)': 'system',
  'Monolith (Dark)': 'monolith',
  'Paper (Warm Light)': 'paper',
  'Graphite (Steel Dark)': 'graphite',
};

export const SettingsView: React.FC<SettingsViewProps> = ({
  platform,
  settingsBusy = false,
  settingsError,
  settings,
  setSettings,
  theme,
  setThemeState,
  startupProfiles,
  handleRunDiagnostics,
  handleVerifyAssets,
  isVerifyingAssets,
  handleDiagnosticReport,
  isGeneratingReport,
  handleUpdateHostlists,
  isUpdatingHostlists,
  handleClearCache,
  handleStopEngine,
}) => {
  const [componentStates, setComponentStates] = React.useState<engine.ComponentLocalState[]>([]);
  const [localError, setLocalError] = React.useState(false);
  const [dnsStatus, setDNSStatus] = React.useState('');
  const [dnsError, setDNSError] = React.useState('');
  const [recovering, setRecovering] = React.useState(false);

  React.useEffect(() => {
    if (settingsBusy || recovering) return;
    let active = true;
    setDNSStatus('');
    backendService.getDNSStatus()
      .then((status) => {
        if (!active) return;
        setDNSStatus(status);
        if (status === 'unmanaged') setDNSError('');
      })
      .catch((error) => { if (active) setDNSError(String(error)); });
    return () => { active = false; };
  }, [settingsBusy, settings.secureDns, recovering]);

  const recover = async () => {
    setRecovering(true);
    setDNSError('');
    try {
      await backendService.recoverDNS();
    } catch (error) {
      setDNSError(String(error));
    } finally {
      setRecovering(false);
    }
  };
  const needsRecovery = !settings.secureDns && (dnsStatus === 'managed' || dnsStatus === 'pending');
  const [onlineUpdates, setOnlineUpdates] = React.useState<Record<string, engine.ComponentUpdateStatus> | null>(null);
  const [isCheckingUpdates, setIsCheckingUpdates] = React.useState(false);
  const [checkError, setCheckError] = React.useState<string | null>(null);

  React.useEffect(() => {
    let active = true;
    if (backendService?.getSystemComponentState) {
      backendService
        .getSystemComponentState()
        .then((state) => {
          if (!active) return;
          if (state?.components?.length) setComponentStates(state.components);
          else setLocalError(true);
        })
        .catch(() => { if (active) setLocalError(true); });
    }
    return () => {
      active = false;
    };
  }, []);

  const handleCheckUpdates = async () => {
    setIsCheckingUpdates(true);
    setCheckError(null);
    setOnlineUpdates(null);
    try {
      const res = await backendService.checkAllUpdates();
      if (res?.components?.length) {
        const updateMap: Record<string, engine.ComponentUpdateStatus> = {};
        res.components.forEach((c) => {
          updateMap[c.component] = c;
        });
        setOnlineUpdates(updateMap);
      } else {
        setCheckError('Сведения о версиях не получены');
      }
    } catch (err) {
      console.error('Failed to check updates:', err);
      setCheckError('Ошибка сети или доступа к GitHub API');
    } finally {
      setIsCheckingUpdates(false);
    }
  };

  return (
    <div className="flex-1 flex flex-col gap-4">
      <div className="bg-[var(--ui-surface-elevated)] border border-[var(--ui-border)] rounded-[var(--ui-radius)] p-4 space-y-4">
        <h3 className="text-sm font-semibold text-[var(--ui-text)]">Параметры системы</h3>
        {settingsError && <p role="alert" className="sticky top-0 z-10 rounded-xl border border-[var(--ui-border-strong)] bg-[var(--ui-panel)] p-3 break-words text-xs text-[var(--ui-text)]">{settingsError}</p>}

        <UICheckbox
          id="autoStart"
          disabled={settingsBusy}
          label="Автозапуск"
          desc="Запускать UNBOUND при входе в систему"
          checked={settings.autoStart}
          onChange={() => setSettings({ ...settings, autoStart: !settings.autoStart })}
        />

        <div className="pl-6 -mt-1">
          <UICheckbox
            id="startMinimized"
            label="Тихий старт"
            desc="При автозапуске системы запускать UNBOUND свёрнутым в фоновом режиме"
            checked={settings.startMinimized}
            onChange={() => setSettings({ ...settings, startMinimized: !settings.startMinimized })}
            disabled={settingsBusy || !settings.autoStart}
          />
        </div>

        <UICheckbox
          id="autoStartProfile"
          disabled={settingsBusy}
          label="Автовключение профиля"
          desc="При запуске UNBOUND автоматически включать выбранный профиль"
          checked={settings.autoStartProfile}
          onChange={() => setSettings({ ...settings, autoStartProfile: !settings.autoStartProfile })}
        />

        <div className="flex flex-col gap-1.5">
          <span className="text-xs font-semibold text-[var(--ui-text-muted)]">Профиль для автовключения</span>
          <UISelect
            value={settings.startupProfileMode}
            disabled={settingsBusy || !settings.autoStartProfile}
            options={['Последний использованный', 'Автоподбор', ...startupProfiles]}
            onChange={(val: string) => setSettings({ ...settings, startupProfileMode: val })}
            up={false}
          />
        </div>

        {/* Network & Engine Behavior Controls */}
        <div className="space-y-3 pt-3 border-t border-[var(--ui-border)]">
          <span className="text-xs font-semibold text-[var(--ui-text-muted)] uppercase block">Сеть и журнал</span>

          <UICheckbox
            id="showLogs"
            disabled={settingsBusy}
            label="Показывать системный журнал"
            desc="Отображать нижнюю панель логов L3/L4 (горячая клавиша Ctrl+J)"
            checked={settings.showLogs}
            onChange={() => setSettings({ ...settings, showLogs: !settings.showLogs })}
          />

          <UICheckbox
            id="autoReconnect"
            disabled={settingsBusy}
            label="Перезапуск движка при сбое"
            desc="Одна попытка запустить тот же готовый профиль после неожиданной остановки. Сетевые ошибки не меняют профиль."
            checked={settings.autoReconnect}
            onChange={() => setSettings({ ...settings, autoReconnect: !settings.autoReconnect })}
          />

          <UICheckbox
            id="secureDns"
            disabled={settingsBusy || recovering || needsRecovery}
            label="Системный DNS 1.1.1.1"
            desc="1.1.1.1 и 1.0.0.1 на активных физических адаптерах, без DoH. Изменение может сохраняться после выхода. При отключении восстанавливаются только неизменённые настройки UNBOUND."
            checked={settings.secureDns}
            onChange={() => setSettings({ ...settings, secureDns: !settings.secureDns })}
          />

          {dnsError && <p role="alert" className="break-words text-xs text-[var(--ui-text)]">{dnsError}</p>}
          {settings.secureDns && dnsStatus && (
            <p role="status" className="text-xs text-[var(--ui-text-muted)]">
              {dnsStatus === 'managed' ? 'Проверено: DNS задан на изменённых адаптерах.' :
                dnsStatus === 'pending' ? 'Адаптер недоступен или DNS изменён. Подключите адаптер и выключите опцию для восстановления.' :
                'Нет записи об изменениях. Отключение опции не сбросит чужой DNS.'}
            </p>
          )}
          {needsRecovery && (
            <button type="button" className="btn-ui-secondary text-xs" disabled={recovering || settingsBusy} onClick={recover}>
              Восстановить прежний DNS
            </button>
          )}

          {platform !== 'darwin' && <UICheckbox
            id="enableTCPTimestamps"
            disabled={settingsBusy}
            label="Временные метки TCP"
            desc="Включать в ОС сейчас и при запуске UNBOUND. Снятие флажка не отключает метки в ОС."
            checked={settings.enableTCPTimestamps}
            onChange={() => setSettings({ ...settings, enableTCPTimestamps: !settings.enableTCPTimestamps })}
          />}

          <UICheckbox
            id="discordCacheAutoClean"
            label="Автоочистка кэша Discord"
            disabled={settingsBusy}
            desc="Очищать при запуске UNBOUND, только если Discord закрыт"
            checked={settings.discordCacheAutoClean}
            onChange={() => setSettings({ ...settings, discordCacheAutoClean: !settings.discordCacheAutoClean })}
          />
        </div>

        {/* Theme Selector */}
        <div className="flex flex-col gap-1.5 pt-2 border-t border-[var(--ui-border)]">
          <span className="text-xs font-semibold text-[var(--ui-text)]">Тема оформления</span>
          <UISelect
            value={THEME_LABELS[theme] || 'Monolith (Dark)'}
            options={['System (Авто)', 'Monolith (Dark)', 'Paper (Warm Light)', 'Graphite (Steel Dark)']}
            onChange={(val: string) => {
              setThemeState(LABEL_TO_THEME[val] || 'monolith');
            }}
            up={false}
          />
        </div>

        {/* Component Versions & Updates */}
        <div className="space-y-2 pt-3 border-t border-[var(--ui-border)]">
          <div className="flex items-center justify-between">
            <span className="text-xs font-semibold text-[var(--ui-text-muted)] uppercase">Обновление компонентов</span>
            <button
              onClick={handleCheckUpdates}
              disabled={isCheckingUpdates || componentStates.length === 0}
              className="text-xs text-[var(--ui-text)] underline disabled:opacity-50"
            >
              {isCheckingUpdates ? 'Проверка...' : 'Проверить обновления'}
            </button>
          </div>

          <p className="text-xs text-[var(--ui-text-muted)]">Только проверка версий. Движок и стратегии обновляются вместе с UNBOUND.</p>
          {localError && <p role="alert" className="text-xs">Не удалось получить локальные версии.</p>}
          {checkError && <p role="alert" className="text-xs">{checkError}</p>}
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 text-xs">
            {componentStates.map((comp) => {
              const online = onlineUpdates ? onlineUpdates[comp.component] : null;
              let statusText = `● ${comp.statusLabel}`;
              let statusClass = 'text-[var(--ui-text-muted)]';

              const remote = comp.component === 'app' || (comp.component === 'engine' && platform !== 'darwin');
              if (!remote || online?.status === 'local_only') {
                statusText = 'Локальные данные';
              } else if (isCheckingUpdates) {
                statusText = 'Проверка…';
              } else if (checkError || (onlineUpdates && !online)) {
                statusText = 'Не проверено';
              } else if (online) {
                if (online.status === 'update_available' && online.latestVersion) {
                  statusText = `Доступно ${online.latestVersion}`;
                  statusClass = 'text-[var(--ui-text)] font-semibold';
                } else if (online.status === 'up_to_date') {
                  statusText = 'Актуально';
                } else {
                  statusText = 'Ошибка проверки';
                }
              }

              return (
                <div key={comp.component} className="p-2.5 rounded-xl bg-[var(--ui-surface-elevated)] border border-[var(--ui-border)]">
                  <div className="text-xs text-[var(--ui-text-muted)]">{comp.name}</div>
                  <div className="font-semibold text-[var(--ui-text)] mt-0.5">{comp.currentVersion}</div>
                  <div className={cn('text-xs mt-0.5', statusClass)}>
                    {statusText}
                  </div>
                </div>
              );
            })}
          </div>
        </div>

        {/* System Actions */}
        <div className="space-y-2 pt-3 border-t border-[var(--ui-border)]">
          <span className="text-xs font-semibold text-[var(--ui-text-muted)] uppercase">Системные действия</span>
          <p className="text-xs text-[var(--ui-text-muted)]">Отчёт включает последнюю завершённую диагностику, без новых запросов и журнала. Перед отправкой проверьте содержимое файла.</p>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2">
            <button onClick={handleRunDiagnostics} className="btn-ui-secondary text-xs">
              <UITerminal className="w-3.5 h-3.5" />
              <span>Диагностика</span>
            </button>

            <button onClick={handleVerifyAssets} disabled={isVerifyingAssets} className="btn-ui-secondary text-xs">
              <UIShield className="w-3.5 h-3.5" />
              <span>Проверка SHA256</span>
            </button>

            <button onClick={handleDiagnosticReport} disabled={isGeneratingReport} className="btn-ui-secondary text-xs">
              <UITerminal className="w-3.5 h-3.5" />
              <span>Отчёт</span>
            </button>

            <button onClick={handleUpdateHostlists} disabled={isUpdatingHostlists} className="btn-ui-secondary text-xs">
              <UIGear className="w-3.5 h-3.5" />
              <span>{isUpdatingHostlists ? 'Обновление…' : 'Дополнить списки из релиза'}</span>
            </button>

            <button onClick={handleClearCache} className="btn-ui-secondary text-xs">
              <UIX className="w-3.5 h-3.5" />
              <span>Кэш Discord</span>
            </button>

            <button onClick={handleStopEngine} className="btn-ui-secondary text-xs">
              <UIX className="w-3.5 h-3.5" />
              <span>Остановить движок</span>
            </button>

            <button
              onClick={async () => {
                try {
                  await backendService.openLogsFolder();
                } catch (err) {
                  console.error('Failed to open logs folder:', err);
                }
              }}
              className="btn-ui-secondary text-xs"
            >
              <UITerminal className="w-3.5 h-3.5" />
              <span>Папка логов</span>
            </button>

            <button
              onClick={async () => {
                try {
                  await backendService.openCurrentLogFile();
                } catch (err) {
                  console.error('Failed to open current log:', err);
                }
              }}
              className="btn-ui-secondary text-xs"
            >
              <UITerminal className="w-3.5 h-3.5" />
              <span>Текущий лог</span>
            </button>
          </div>

          <button
            onClick={async () => {
              try {
                await windowService.quit();
              } catch {}
            }}
            className="w-full mt-3 py-2 text-xs font-semibold rounded-xl bg-red-600/20 text-red-400 border border-red-500/30 hover:bg-red-600/30 transition-colors"
          >
            Завершить приложение
          </button>
        </div>
      </div>
    </div>
  );
};
