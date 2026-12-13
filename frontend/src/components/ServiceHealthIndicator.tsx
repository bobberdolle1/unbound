import type { ServiceHealth } from '../hooks/useServiceHealth';

interface ServiceHealthIndicatorProps {
  serviceHealth: ServiceHealth;
  onOpenDiagnostics: () => void;
}

const statusLabels: Record<ServiceHealth['status'], string> = {
  stopped: 'Остановлены',
  pending: 'Ожидание результата',
  paused: 'Пауза',
  ok: 'Все пройдены',
  partial: 'Пройдены частично',
  failed: 'Все проверки неудачны',
  error: 'Ошибка проверки',
  stale: 'Данные устарели',
};

const failureLabels: Record<string, string> = {
  DNS_FAILURE: 'Ошибка DNS',
  CONNECT_TIMEOUT: 'Время ожидания истекло',
  CONNECTION_RESET: 'Соединение сброшено',
  TLS_FAILURE: 'Ошибка TLS',
};

const checkedAtFormat = new Intl.DateTimeFormat('ru-RU', {
  day: '2-digit', month: '2-digit', year: 'numeric',
  hour: '2-digit', minute: '2-digit', second: '2-digit',
});

export function ServiceHealthIndicator({ serviceHealth, onOpenDiagnostics }: ServiceHealthIndicatorProps) {
  const { status, serviceStatus, services, checkedAt, uncertain } = serviceHealth;
  const targets = Object.keys(serviceStatus);
  const noData = !targets.length && (status === 'ok' || status === 'partial' || status === 'failed');

  return (
    <details className="app-no-drag bg-[var(--ui-surface-elevated)] border border-[var(--ui-border)] rounded-[var(--ui-radius)] text-xs text-[var(--ui-text)]">
      <summary className="cursor-pointer rounded-[var(--ui-radius)] px-4 py-3 leading-5">
        <span className="font-semibold">Проверки TLS</span>{' '}
        <span role="status" className="text-[var(--ui-text-muted)]">
          {noData ? 'Нет данных' : statusLabels[status]}
          {targets.length > 0 && (
            <span className="ml-2 whitespace-nowrap">
              Успешно: <strong className="font-mono text-[var(--ui-text)]">{Object.keys(services).length}/{targets.length}</strong>
            </span>
          )}
          {uncertain && <span> · Возможно влияние других программ</span>}
        </span>
      </summary>
      <div className="border-t border-[var(--ui-border)] px-4 py-3 space-y-2 text-[var(--ui-text-muted)]">
        {checkedAt > 0 ? (
          <p>Последняя проверка: {checkedAtFormat.format(checkedAt)}</p>
        ) : (
          <p>Результатов пока нет</p>
        )}
        {targets.length > 0 && (
          <dl className="space-y-1">
            {targets.map(target => {
              const result = serviceStatus[target];
              const latency = services[target];
              return (
                <div key={target} className="flex flex-wrap justify-between gap-x-2">
                  <dt className="break-all text-[var(--ui-text)]">{target}</dt>
                  <dd className="tabular-nums">
                    {result === 'ok'
                      ? `Успешно · ${latency === 0 ? '<1' : latency} мс`
                      : failureLabels[result] ?? 'Не удалось подключиться'}
                  </dd>
                </div>
              );
            })}
          </dl>
        )}
        <p>
          Проверяется только соединение TLS по текущему маршруту, в том числе через VPN.
          Результат не доказывает, что сработала стратегия. Видео и голосовая связь не проверяются.
        </p>
        <button type="button" className="btn-ui-secondary" onClick={onOpenDiagnostics}>
          Запустить диагностику
        </button>
      </div>
    </details>
  );
}
