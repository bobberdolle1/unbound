import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/react';
import { UICheckbox } from '../components/UICheckbox';
import { UISelect } from '../components/UISelect';
import { ServiceHealthIndicator } from '../components/ServiceHealthIndicator';
import type { ServiceHealth } from '../hooks/useServiceHealth';

describe('Frontend UI Components', () => {
  describe('UICheckbox', () => {
    it('should render label and description correctly', () => {
      render(
        <UICheckbox
          checked={false}
          onChange={() => {}}
          label="AutoStart"
          desc="Launch app on system startup"
        />
      );

      expect(screen.getByText('AutoStart')).toBeDefined();
      expect(screen.getByText('Launch app on system startup')).toBeDefined();
    });

    it('should trigger onChange callback on click and keyboard events', () => {
      const handleChange = vi.fn();
      render(
        <UICheckbox
          checked={false}
          onChange={handleChange}
          label="TCP Timestamps"
          desc="Enable TCP timestamps"
        />
      );

      const checkbox = screen.getByRole('checkbox');
      fireEvent.click(checkbox);
      expect(handleChange).toHaveBeenCalledTimes(1);

      fireEvent.keyDown(checkbox, { key: 'Enter' });
      expect(handleChange).toHaveBeenCalledTimes(2);

      fireEvent.keyDown(checkbox, { key: ' ' });
      expect(handleChange).toHaveBeenCalledTimes(3);
    });
  });

  describe('UISelect', () => {
    it('should display selected value and toggle options dropdown', () => {
      const handleChange = vi.fn();
      const options = ['Profile A', 'Profile B', 'Profile C'];

      render(
        <UISelect
          value="Profile A"
          options={options}
          onChange={handleChange}
        />
      );

      expect(screen.getByText('Profile A')).toBeDefined();

      // Click to open dropdown
      const combobox = screen.getByRole('combobox');
      fireEvent.click(combobox);
      expect(screen.getByText('Profile B')).toBeDefined();
      expect(screen.getByText('Profile C')).toBeDefined();

      // Select option
      fireEvent.click(screen.getByText('Profile B'));
      expect(handleChange).toHaveBeenCalledWith('Profile B');
    });
  });

  describe('ServiceHealthIndicator', () => {
    const empty: ServiceHealth = {
      status: 'pending', checkedAt: 0, services: {}, serviceStatus: {}, uncertain: false,
    };

    it.each([
      ['stopped', 'Остановлены'],
      ['pending', 'Ожидание результата'],
      ['paused', 'Пауза'],
      ['error', 'Ошибка проверки'],
      ['failed', 'Нет данных'],
    ] as const)('distinguishes %s from measured failures', (status, label) => {
      render(<ServiceHealthIndicator serviceHealth={{ ...empty, status }} onOpenDiagnostics={vi.fn()} />);
      expect(screen.getByRole('status').textContent).toBe(label);
      expect(screen.queryByText(/мс|Последняя проверка/)).toBeNull();
    });

    it('counts successful TLS probes, flags uncertainty and shows latency only for successes', () => {
      const health: ServiceHealth = {
        status: 'partial',
        checkedAt: 1700000000000,
        services: { YouTube: 0, Discord: 24 },
        serviceStatus: { YouTube: 'ok', Discord: 'ok', Instagram: 'DNS_FAILURE' },
        uncertain: true,
      };
      render(<ServiceHealthIndicator serviceHealth={health} onOpenDiagnostics={vi.fn()} />);

      const summary = screen.getByRole('status').textContent;
      expect(summary).toContain('Пройдены частично');
      expect(summary).toContain('2/3');
      expect(summary).toContain('Возможно влияние других программ');
      expect(summary).not.toContain('мс');

      fireEvent.click(screen.getByText('Проверки TLS'));
      expect(screen.getByText('YouTube').parentElement?.textContent).toContain('<1 мс');
      expect(screen.getByText('Discord').parentElement?.textContent).toContain('24 мс');
      const failed = screen.getByText('Instagram').parentElement?.textContent;
      expect(failed).toContain('Ошибка DNS');
      expect(failed).not.toContain('мс');
      expect(screen.getByText(/Последняя проверка: .*2023.*\d{2}:\d{2}:\d{2}/)).toBeDefined();
      expect(screen.getByText(/текущему маршруту.*VPN/).textContent).toContain('Видео и голосовая связь не проверяются');
    });

    it('marks previous successes stale and replaces them with measured failures', () => {
      const health: ServiceHealth = {
        ...empty, status: 'ok', checkedAt: 1700000000000,
        services: { Discord: 35 }, serviceStatus: { Discord: 'ok' },
      };
      const onOpenDiagnostics = vi.fn();
      const { rerender } = render(
        <ServiceHealthIndicator serviceHealth={health} onOpenDiagnostics={onOpenDiagnostics} />
      );
      expect(screen.getByRole('status').textContent).toMatch(/Все пройдены.*1\/1/);

      rerender(
        <ServiceHealthIndicator serviceHealth={{ ...health, status: 'stale' }} onOpenDiagnostics={onOpenDiagnostics} />
      );
      expect(screen.getByRole('status').textContent).toMatch(/Данные устарели.*1\/1/);
      expect(screen.queryByText(/Все пройдены/)).toBeNull();

      rerender(
        <ServiceHealthIndicator
          serviceHealth={{ ...empty, status: 'failed', checkedAt: 1700000010000, serviceStatus: { Discord: 'TLS_FAILURE' } }}
          onOpenDiagnostics={onOpenDiagnostics}
        />
      );
      expect(screen.getByRole('status').textContent).toMatch(/Все проверки неудачны.*0\/1/);
      expect(screen.getByText('Ошибка TLS')).toBeDefined();
      expect(screen.queryByText(/мс/)).toBeNull();
    });
  });
});
