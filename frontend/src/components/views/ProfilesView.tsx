import React from 'react';
import { cn } from '../../lib/cn';
import { customProfileName, groupProfiles } from '../../lib/profiles';
import { UICheck, UIGear, UIStar, UIZap } from '../icons';

interface ProfilesViewProps {
  sortedProfiles: string[];
  selectedProfile: string;
  setSelectedProfile: (profile: string) => void;
  favoriteProfiles: string[];
  platform: string;
  isConnected: boolean;
  isBusy: boolean;
  openLuaEditor: () => void;
  openStrategyLab?: () => void;
}

export const ProfilesView: React.FC<ProfilesViewProps> = ({
  sortedProfiles,
  selectedProfile,
  setSelectedProfile,
  favoriteProfiles,
  platform,
  isConnected,
  isBusy,
  openLuaEditor,
  openStrategyLab,
}) => {
  const id = React.useId();
  const locked = isConnected || isBusy;
  const profiles = new Set(sortedProfiles);
  const hasBuilder = profiles.has(customProfileName);
  const groups = groupProfiles(profiles, favoriteProfiles, platform);

  return (
    <div className="min-w-0 space-y-4 rounded-[var(--ui-radius)] border border-[var(--ui-border)] bg-[var(--ui-surface-elevated)] p-3 sm:p-4">
      <div className="space-y-1">
        <h3 className="text-sm font-semibold text-[var(--ui-text)]">Управление профилями обхода</h3>
        <p className="text-xs text-[var(--ui-text-muted)]">
          {isConnected
            ? 'Чтобы сменить профиль, остановите движок на главном экране.'
            : isBusy
            ? 'Выбор профиля недоступен во время запуска и автоподбора.'
            : profiles.size === 0
            ? 'Нет доступных профилей.'
            : 'Выберите профиль здесь и запустите его на главном экране.'}
        </p>
      </div>

      {(openStrategyLab || hasBuilder) && (
        <div className="flex flex-wrap gap-2">
          {openStrategyLab && (
            <button type="button" className="btn-ui-secondary flex-auto" disabled={locked} onClick={openStrategyLab}>
              <UIZap className="h-4 w-4" />
              Strategy Lab
            </button>
          )}
          {hasBuilder && (
            <button type="button" className="btn-ui-secondary flex-auto" disabled={locked} onClick={openLuaEditor}>
              <UIGear className="h-4 w-4" />
              Конструктор Lua
            </button>
          )}
        </div>
      )}

      {Array.from(groups, ([section, rows], groupIndex) => rows.length > 0 && (
        <fieldset key={section} className="min-w-0">
          <legend className="mb-1.5 text-xs font-semibold text-[var(--ui-text)]">{section}</legend>
          <div className="grid grid-cols-1 gap-1.5 sm:grid-cols-2">
            {rows.map(({ name, hint }, index) => {
              const selected = name === selectedProfile;
              const hintId = `${id}-${groupIndex}-${index}`;
              return (
                <button
                  key={name}
                  type="button"
                  aria-label={name}
                  aria-describedby={hint ? hintId : undefined}
                  aria-pressed={selected}
                  disabled={locked}
                  onClick={() => setSelectedProfile(name)}
                  className={cn(
                    'flex min-h-10 min-w-0 items-center gap-2 rounded-[var(--ui-radius)] border px-3 py-2 text-left text-xs transition-colors enabled:cursor-pointer disabled:cursor-not-allowed',
                    selected
                      ? 'border-[var(--ui-border-strong)] bg-[var(--ui-panel)]'
                      : 'border-[var(--ui-border)] enabled:hover:bg-[var(--ui-surface-hover)]'
                  )}
                >
                  <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                    <span className="block font-medium text-[var(--ui-text)]">{name}</span>
                    {hint && <span id={hintId} className="mt-0.5 block text-[var(--ui-text-muted)]">{hint}</span>}
                  </span>
                  {section === 'Избранное' && <UIStar className="h-3.5 w-3.5 shrink-0 fill-current" />}
                  {selected && <UICheck className="h-4 w-4 shrink-0" />}
                </button>
              );
            })}
          </div>
        </fieldset>
      ))}
    </div>
  );
};
