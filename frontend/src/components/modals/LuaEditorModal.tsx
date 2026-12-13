import { useEffect, useState } from 'react';
import { defaultLuaConfig, generateLuaCode, modifiers, packets, parseLuaCode, positions, type LuaConfig } from '../../lib/lua';
import { backendService } from '../../services/backend';
import { UIX } from '../icons';

interface LuaEditorProps {
  onClose: () => void;
  onSaved: () => void;
}

function Choice<K extends string>({ label, value, options, onChange }: {
  label: string; value: K; options: Record<K, string>; onChange: (value: K) => void;
}) {
  return (
    <label className="block space-y-1">
      <span>{label}</span>
      <span className="relative block">
        <select value={value} aria-label={label} onChange={(e) => onChange(e.target.value as K)}
          className="appearance-none w-full p-2.5 pr-8 bg-[var(--ui-bg)] text-[var(--ui-text)] border border-[var(--ui-border)] rounded-lg">
          {(Object.keys(options) as K[]).map((key) => <option key={key} value={key}>{options[key]}</option>)}
        </select>
        <svg aria-hidden="true" viewBox="0 0 16 16" className="pointer-events-none absolute right-3 top-1/2 -translate-y-1/2 w-4 h-4">
          <path d="M4 6l4 4 4-4" stroke="currentColor" fill="none" strokeWidth="1.5" />
        </svg>
      </span>
    </label>
  );
}

export function LuaEditorModal({ onClose, onSaved }: LuaEditorProps) {
  const [original, setOriginal] = useState<string>();
  const [code, setCode] = useState('');
  const [showCode, setShowCode] = useState(false);
  const [saving, setSaving] = useState(false);
  const [discard, setDiscard] = useState(false);
  const [error, setError] = useState('');
  const config = showCode ? null : parseLuaCode(code);

  useEffect(() => {
    let closed = false;
    backendService.loadCustomScript().then((text) => {
      if (closed) return;
      const initial = text || generateLuaCode(defaultLuaConfig);
      setOriginal(initial);
      setCode(initial);
      setShowCode(!parseLuaCode(initial));
    }).catch((err) => {
      if (!closed) setError(`Не удалось открыть файл Lua: ${err}`);
    });
    return () => { closed = true; };
  }, []);

  function update(text: string) {
    setCode(text);
    setError('');
    setDiscard(false);
  }
  function change(patch: Partial<LuaConfig>) {
    if (config) update(generateLuaCode({ ...config, ...patch }));
  }
  function close() {
    if (saving) return;
    if (original !== undefined && code !== original && !discard) setDiscard(true);
    else onClose();
  }
  async function save() {
    setSaving(true);
    setError('');
    try {
      await backendService.saveCustomScript(code);
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err));
      setSaving(false);
      return;
    }
    onSaved();
  }

  return (
    <div className="fixed inset-0 z-[9990] flex items-center justify-center bg-black/70 backdrop-blur-sm p-3 app-no-drag">
      <div role="dialog" aria-modal="true" aria-labelledby="lua-title" onKeyDown={(e) => {
        if (e.key === 'Escape') { e.stopPropagation(); if (discard) setDiscard(false); else close(); }
      }} className="w-full max-w-lg max-h-full overflow-y-auto bg-[var(--ui-panel)] border border-[var(--ui-border-strong)] rounded-2xl p-5 space-y-4 text-xs text-[var(--ui-text-muted)] shadow-2xl">
        <div className="flex justify-between items-center">
          <div>
            <h3 id="lua-title" className="text-sm font-semibold text-[var(--ui-text)]">Конструктор Lua</h3>
            <p>Custom Profile · TLS ClientHello · TCP 443</p>
          </div>
          <button autoFocus aria-label="Закрыть редактор" disabled={saving} onClick={close} className="p-2"><UIX className="w-4 h-4" /></button>
        </div>
        {original === undefined ? !error && <p>Загрузка…</p> : (
          <fieldset disabled={saving || discard} className="min-w-0 space-y-3">
            <div className="grid grid-cols-2 gap-2">
              <button aria-pressed={!showCode} onClick={() => setShowCode(false)} className={!showCode ? 'btn-ui-primary' : 'btn-ui-secondary'}>Параметры</button>
              <button aria-pressed={showCode} onClick={() => setShowCode(true)} className={showCode ? 'btn-ui-primary' : 'btn-ui-secondary'}>Код Lua</button>
            </div>
            {showCode ? (
              <>
                <textarea aria-label="Исходный код Lua" value={code} spellCheck={false} onChange={(e) => update(e.target.value)}
                  className="w-full h-[32vh] min-h-32 p-3 font-mono border rounded-lg bg-[var(--ui-bg)] text-[var(--ui-text)] border-[var(--ui-border)]" />
                <p>Движок вызывает multisplit. При сохранении проверяется синтаксис, не безопасность кода. Запускайте только доверенные скрипты: они получают права движка.</p>
              </>
            ) : config ? (
              <>
                <Choice label="Разделение пакета" options={positions} value={config.pos} onChange={(pos) => change({ pos })} />
                <Choice label="Дополнительный пакет" options={packets} value={config.fakeBlob} onChange={(fakeBlob) =>
                  change(fakeBlob === 'none' ? { fakeBlob, fool: 'none', ttl: 0 } : { fakeBlob })} />
                {config.fakeBlob !== 'none' && <>
                  <Choice label="Изменение дополнительного пакета" options={modifiers} value={config.fool} onChange={(fool) => change({ fool })} />
                  <label className="block">TTL дополнительного пакета: {config.ttl || 'по умолчанию'}
                    <input type="range" min={0} max={12} value={config.ttl} onChange={(e) => change({ ttl: e.target.valueAsNumber })} className="mt-2 w-full accent-[var(--ui-text)]" />
                  </label>
                </>}
              </>
            ) : (
              <>
                <p>Это ручной код или старая версия шаблона. Настройки нельзя восстановить без потери правок. При замене изменится только черновик.</p>
                <button className="btn-ui-secondary" onClick={() => update(generateLuaCode(defaultLuaConfig))}>Заменить черновик шаблоном</button>
              </>
            )}
            <p>Для применения выберите Custom Profile и запустите движок на главной.</p>
          </fieldset>
        )}
        {error && <p role="alert" className="break-words text-[var(--ui-text)]">{error}</p>}
        {discard && <p role="alert">Закрыть без сохранения изменений?</p>}
        <div className="flex flex-wrap gap-2 pt-3 border-t border-[var(--ui-border)]">
          <button disabled={saving} onClick={discard ? () => setDiscard(false) : close} className="btn-ui-secondary flex-1">{discard ? 'Вернуться' : 'Отмена'}</button>
          {discard ? <button onClick={onClose} className="btn-ui-primary flex-1">Не сохранять</button> : (
            <button disabled={saving || original === undefined || (!showCode && !config)} onClick={save} className="btn-ui-primary flex-1">{saving ? 'Сохранение…' : 'Сохранить'}</button>
          )}
        </div>
      </div>
    </div>
  );
}
