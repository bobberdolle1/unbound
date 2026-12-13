import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { renderHook, act } from '@testing-library/react';
import { useEngineEvents } from '../hooks/useEngineEvents';
import { useServiceHealth } from '../hooks/useServiceHealth';
import { useLogJournal } from '../hooks/useLogJournal';
import { eventBus } from '../services/window';
import { backendService } from '../services/backend';

vi.mock('../services/window', () => {
  const unsubFns = {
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
  };

  const capturedHandlers: Record<string, (...args: unknown[]) => void> = {};

  return {
    windowService: {
      minimise: vi.fn(),
      toggleMaximise: vi.fn(),
      hideToTray: vi.fn(),
      quit: vi.fn(),
      showNotification: vi.fn(),
    },
    eventBus: {
      onStatusChanged: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onStatusChanged = cb;
        return unsubFns.onStatusChanged;
      }),
      onEnginesChanged: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onEnginesChanged = cb;
        return unsubFns.onEnginesChanged;
      }),
      onPrivilegeError: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onPrivilegeError = cb;
        return unsubFns.onPrivilegeError;
      }),
      onEngineError: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onEngineError = cb;
        return unsubFns.onEngineError;
      }),
      onProfileChanged: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onProfileChanged = cb;
        return unsubFns.onProfileChanged;
      }),
      onProfileError: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onProfileError = cb;
        return unsubFns.onProfileError;
      }),
      onNotification: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onNotification = cb;
        return unsubFns.onNotification;
      }),
      onAutotuneStart: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onAutotuneStart = cb;
        return unsubFns.onAutotuneStart;
      }),
      onAutotuneProgress: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onAutotuneProgress = cb;
        return unsubFns.onAutotuneProgress;
      }),
      onAutotuneLog: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onAutotuneLog = cb;
        return unsubFns.onAutotuneLog;
      }),
      onEngineLog: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onEngineLog = cb;
        return unsubFns.onEngineLog;
      }),
      onAutotuneComplete: vi.fn().mockImplementation((cb) => {
        capturedHandlers.onAutotuneComplete = cb;
        return unsubFns.onAutotuneComplete;
      }),
      unsubFns,
      capturedHandlers,
    },
  };
});

vi.mock('../services/backend', () => ({
  backendService: {
    getLivePing: vi.fn(),
    getLogs: vi.fn().mockResolvedValue(['log line 1', 'log line 2']),
    exportLogs: vi.fn().mockResolvedValue(true),
    getProfiles: vi.fn().mockResolvedValue(['preset_1']),
  },
}));

describe('Hooks Lifecycle & Error Handling Tests', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  describe('useEngineEvents Lifecycle', () => {
    it('subscribes once without re-registering on re-render, handles profile events, and unsubscribes on unmount', () => {
      const onProfileChanged1 = vi.fn();
      const onProfileChanged2 = vi.fn();
      const onProfileError = vi.fn();

      const { rerender, unmount } = renderHook(
        ({ onProf }) =>
          useEngineEvents({
            onStatusChange: vi.fn(),
            onEnginesChange: vi.fn(),
            onPrivilegeError: vi.fn(),
            onAddToast: vi.fn(),
            onAutotuneStart: vi.fn(),
            onAutotuneProgress: vi.fn(),
            onAutotuneLog: vi.fn(),
            onEngineLog: vi.fn(),
            onAutotuneComplete: vi.fn(),
            onProfileChanged: onProf,
            onProfileError,
          }),
        { initialProps: { onProf: onProfileChanged1 } }
      );

      expect(eventBus.onStatusChanged).toHaveBeenCalledTimes(1);
      expect(eventBus.onProfileChanged).toHaveBeenCalledTimes(1);
      expect(eventBus.onProfileError).toHaveBeenCalledTimes(1);

      // Re-render with fresh inline handlers: must NOT unsubscribe or re-subscribe
      rerender({ onProf: onProfileChanged2 });
      expect(eventBus.onStatusChanged).toHaveBeenCalledTimes(1);
      expect(eventBus.onProfileChanged).toHaveBeenCalledTimes(1);

      const unsubs = (eventBus as unknown as { unsubFns: Record<string, ReturnType<typeof vi.fn>> }).unsubFns;
      Object.keys(unsubs).forEach((key) => {
        expect(unsubs[key]).not.toHaveBeenCalled();
      });

      // Latest handler ref is invoked
      const captured = (eventBus as unknown as { capturedHandlers: Record<string, (...args: unknown[]) => void> })
        .capturedHandlers;
      act(() => {
        captured.onProfileChanged('new_profile_v2');
        captured.onProfileError('Все профили заблокированы');
      });
      expect(onProfileChanged1).not.toHaveBeenCalled();
      expect(onProfileChanged2).toHaveBeenCalledWith('new_profile_v2');
      expect(onProfileError).toHaveBeenCalledWith('Все профили заблокированы');

      unmount();

      Object.keys(unsubs).forEach((key) => {
        expect(unsubs[key]).toHaveBeenCalledTimes(1);
      });
    });
  });

  describe('useServiceHealth', () => {
    const probe = vi.mocked(backendService.getLivePing);
    const healthy = () => ({
      active: true,
      status: 'ok',
      checkedAt: Date.now(),
      services: { Discord: 24 },
      serviceStatus: { Discord: 'ok' },
      uncertain: false,
    });

    function delayedProbe(delay: number) {
      const reading = healthy();
      return new Promise<typeof reading>((resolve) => setTimeout(() => resolve(reading), delay));
    }

    async function advance(ms: number) {
      await act(async () => {
        await vi.advanceTimersByTimeAsync(ms);
      });
    }

    beforeEach(() => {
      probe.mockReset().mockImplementation(async () => healthy());
    });

    it('checks immediately when running and replaces results every 15s without inventing failed latencies', async () => {
      probe.mockImplementationOnce(async () => ({
        ...healthy(),
        status: 'partial',
        serviceStatus: { Discord: 'ok', YouTube: 'TLS_FAILURE' },
        uncertain: true,
      }));
      const { result, unmount } = renderHook(() => useServiceHealth('Running', false, false, 'A'));
      expect(result.current.status).toBe('pending');
      await advance(0);
      expect(result.current).toMatchObject({
        status: 'partial',
        serviceStatus: { Discord: 'ok', YouTube: 'TLS_FAILURE' },
        uncertain: true,
      });
      expect(result.current.services).toEqual({ Discord: 24 });
      const firstCheck = result.current.checkedAt;
      await advance(14_999);
      expect(probe).toHaveBeenCalledTimes(1);
      await advance(1);
      expect(result.current).toMatchObject({ status: 'ok', checkedAt: firstCheck + 15_000, uncertain: false });
      expect(result.current.serviceStatus).toEqual({ Discord: 'ok' });
      unmount();
      await advance(45_000);
      expect(probe).toHaveBeenCalledTimes(2);
    });

    it('expires a managed measurement at its actual age even if the refresh hangs, without overlapping polls', async () => {
      const checkedAt = Date.now() - 3_000;
      probe.mockResolvedValueOnce({ ...healthy(), checkedAt }).mockImplementationOnce(() => delayedProbe(90_000));
      const { result, unmount } = renderHook(() => useServiceHealth('Stopped', true, false, 'managed'));
      await advance(0);
      expect(result.current.status).toBe('ok');
      await advance(36_999);
      expect(result.current.status).toBe('ok');
      await advance(1);
      expect(result.current).toMatchObject({ status: 'stale', checkedAt });
      expect(result.current.services).toEqual({});
      await advance(30_000);
      expect(probe).toHaveBeenCalledTimes(2);
      unmount();
    });

    it('expires a hung initial check and does not present an already expired reply as fresh', async () => {
      probe.mockImplementationOnce(() => delayedProbe(41_000));
      const { result, unmount } = renderHook(() => useServiceHealth('Running', false, false, 'A'));
      await advance(40_000);
      expect(result.current.status).toBe('stale');
      expect(result.current.checkedAt).toBe(0);
      await advance(1_000);
      expect(result.current.status).toBe('stale');
      expect(result.current.services).toEqual({});
      await advance(4_000);
      expect(result.current.status).toBe('ok');
      unmount();
    });

    it('clears results and suspends checks while stopped or paused, including managed mode', async () => {
      const { result, rerender, unmount } = renderHook(
        ({ status, managed, paused }) => useServiceHealth(status, managed, paused, 'A'),
        { initialProps: { status: 'Stopped', managed: false, paused: false } }
      );
      await advance(45_000);
      expect(result.current.status).toBe('stopped');
      expect(probe).not.toHaveBeenCalled();
      rerender({ status: 'Running', managed: false, paused: false });
      await advance(0);
      expect(result.current.status).toBe('ok');
      rerender({ status: 'Running', managed: false, paused: true });
      expect(result.current.status).toBe('paused');
      expect(result.current.services).toEqual({});
      rerender({ status: 'Stopped', managed: true, paused: true });
      await advance(45_000);
      expect(result.current.status).toBe('paused');
      expect(probe).toHaveBeenCalledTimes(1);
      rerender({ status: 'Stopped', managed: true, paused: false });
      expect(result.current.status).toBe('pending');
      await advance(0);
      expect(result.current.status).toBe('ok');
      rerender({ status: 'Stopped', managed: false, paused: false });
      await advance(45_000);
      expect(result.current.status).toBe('stopped');
      expect(result.current.checkedAt).toBe(0);
      expect(result.current.services).toEqual({});
      expect(probe).toHaveBeenCalledTimes(2);
      unmount();
    });

    it('never displays the old session during an identity change or accepts its late refresh', async () => {
      const seen: string[] = [];
      const { result, rerender, unmount } = renderHook(
        (identity) => {
          const health = useServiceHealth('Running', false, false, identity);
          seen.push(health.status);
          return health;
        },
        { initialProps: 'A' }
      );
      await advance(0);
      probe.mockImplementationOnce(() => delayedProbe(1_000));
      await advance(15_000);
      probe.mockImplementationOnce(async () => ({
        ...healthy(),
        status: 'failed',
        services: {},
        serviceStatus: { Discord: 'DNS_FAILURE' },
      }));
      seen.length = 0;
      rerender('B');
      expect(seen[0]).toBe('pending');
      expect(result.current.services).toEqual({});
      await advance(0);
      expect(result.current.status).toBe('failed');
      await advance(1_000);
      expect(result.current.status).toBe('failed');
      expect(result.current.services).toEqual({});
      unmount();
    });

    it('ignores a late reply after stopping and does not restart polling after unmount', async () => {
      probe.mockImplementation(() => delayedProbe(1_000));
      const { result, rerender, unmount } = renderHook((status) => useServiceHealth(status, false, false, 'A'), {
        initialProps: 'Running',
      });
      await advance(0);
      rerender('Stopped');
      await advance(1_000);
      expect(result.current.status).toBe('stopped');
      expect(result.current.services).toEqual({});
      rerender('Running');
      await advance(0);
      unmount();
      await advance(60_000);
      expect(probe).toHaveBeenCalledTimes(2);
    });

    it('clears prior readings on transport errors and malformed replies and recovers on the next valid check', async () => {
      const { result, unmount } = renderHook(() => useServiceHealth('Running', false, false, 'A'));
      await advance(0);
      expect(result.current.status).toBe('ok');
      probe.mockRejectedValueOnce(new Error('Network error'));
      await advance(15_000);
      expect(result.current.status).toBe('error');
      expect(result.current.services).toEqual({});
      for (const invalid of [{ checkedAt: 0 }, { services: {} }, { services: { Discord: -1 } }, { status: 'failed' }]) {
        probe.mockResolvedValueOnce({ ...healthy(), ...invalid });
        await advance(15_000);
        expect(result.current.status).toBe('error');
        expect(result.current.services).toEqual({});
      }
      await advance(15_000);
      expect(result.current.status).toBe('ok');
      unmount();
    });
  });

  describe('useLogJournal Interval & Lifecycle', () => {
    it('polls logs every 2s only when Running and not scanning, and toggles expansion', async () => {
      const { result, rerender, unmount } = renderHook(
        ({ status, isScanning }) => useLogJournal(status, isScanning),
        { initialProps: { status: 'Stopped', isScanning: false } }
      );

      expect(result.current.isExpanded).toBe(false);
      act(() => {
        result.current.toggleExpanded();
      });
      expect(result.current.isExpanded).toBe(true);

      // Stopped status -> no polling
      act(() => {
        vi.advanceTimersByTime(6000);
      });
      expect(backendService.getLogs).not.toHaveBeenCalled();

      // Change to Running
      rerender({ status: 'Running', isScanning: false });
      await act(async () => {
        vi.advanceTimersByTime(2000);
      });
      expect(backendService.getLogs).toHaveBeenCalledTimes(1);

      // Change to isScanning = true -> polling pauses
      rerender({ status: 'Running', isScanning: true });
      await act(async () => {
        vi.advanceTimersByTime(4000);
      });
      expect(backendService.getLogs).toHaveBeenCalledTimes(1);

      unmount();
    });
  });
});
