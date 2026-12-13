import { useEffect, useMemo, useState } from 'react';
import { backendService } from '../services/backend';

export type ServiceHealth = {
  status: 'stopped' | 'pending' | 'paused' | 'ok' | 'partial' | 'failed' | 'error' | 'stale';
  checkedAt: number;
  services: Record<string, number>;
  serviceStatus: Record<string, string>;
  uncertain: boolean;
};

const REFRESH_MS = 15_000;
const MAX_AGE_MS = 40_000;
const STOPPED: ServiceHealth = { status: 'stopped', checkedAt: 0, services: {}, serviceStatus: {}, uncertain: false };
const PAUSED: ServiceHealth = { ...STOPPED, status: 'paused' };
const PENDING: ServiceHealth = { ...STOPPED, status: 'pending' };
const ERROR: ServiceHealth = { ...STOPPED, status: 'error' };

type ProbeMaps = Pick<ServiceHealth, 'services' | 'serviceStatus'>;

function validProbes(data: Record<string, unknown>): data is Record<string, unknown> & ProbeMaps {
  const { services, serviceStatus, status } = data;
  if (!services || typeof services !== 'object' || Array.isArray(services)) return false;
  if (!serviceStatus || typeof serviceStatus !== 'object' || Array.isArray(serviceStatus)) return false;

  const targets = Object.entries(serviceStatus);
  if (!targets.length) return false;
  let passed = 0;
  for (const [name, result] of targets) {
    if (!name.trim() || typeof result !== 'string') return false;
    if (result !== 'ok') {
      if (!/^[A-Z][A-Z_]*$/.test(result)) return false;
      continue;
    }
    const latency = (services as Record<string, unknown>)[name];
    if (typeof latency !== 'number' || !Number.isFinite(latency) || latency < 0) return false;
    passed++;
  }
  if (Object.keys(services).length !== passed) return false;
  return status === (passed === targets.length ? 'ok' : passed === 0 ? 'failed' : 'partial');
}

function decodeHealth(data: Record<string, unknown>): ServiceHealth {
  if (!data || typeof data.active !== 'boolean') return ERROR;
  const { status, checkedAt, uncertain } = data;
  if (status === 'stopped' && !data.active) return STOPPED;
  if (status === 'paused') return PAUSED;
  if (
    !data.active ||
    (status !== 'ok' && status !== 'partial' && status !== 'failed') ||
    typeof checkedAt !== 'number' ||
    !Number.isSafeInteger(checkedAt) ||
    checkedAt <= 0 ||
    checkedAt > Date.now() ||
    typeof uncertain !== 'boolean' ||
    !validProbes(data)
  ) {
    return ERROR;
  }
  return { status, checkedAt, services: data.services, serviceStatus: data.serviceStatus, uncertain };
}

export function useServiceHealth(status: string, managedActive: boolean, paused: boolean, identity: string): ServiceHealth {
  // Even a stop/start with the same profile must hide the previous result on the first render.
  const session = useMemo(() => ({ status, managedActive, paused, identity }), [status, managedActive, paused, identity]);
  const initial = status !== 'Running' && !managedActive ? STOPPED : paused ? PAUSED : PENDING;
  const [snapshot, setSnapshot] = useState<{ session: typeof session; health: ServiceHealth }>();

  useEffect(() => {
    if (initial !== PENDING) return;
    let disposed = false;
    let inFlight = false;
    let last = initial;

    function publish(health: ServiceHealth) {
      if (last.status === health.status && last.checkedAt === health.checkedAt && last.uncertain === health.uncertain) {
        return;
      }
      last = health;
      setSnapshot({ session, health });
    }

    function expire({ checkedAt, uncertain }: ServiceHealth = last) {
      publish({ ...STOPPED, status: 'stale', checkedAt, uncertain });
    }

    // Expiry is independent of the refresh loop: even a hung first request must leave pending.
    let expiry = setTimeout(expire, MAX_AGE_MS);
    async function poll() {
      if (disposed || inFlight) return;
      inFlight = true;
      let health: ServiceHealth;
      try {
        health = decodeHealth(await backendService.getLivePing());
      } catch {
        health = ERROR;
      }
      inFlight = false;
      if (disposed) return;

      clearTimeout(expiry);
      if (health.checkedAt) {
        const remaining = health.checkedAt + MAX_AGE_MS - Date.now();
        if (remaining <= 0) {
          expire(health);
          return;
        }
        expiry = setTimeout(expire, remaining);
      }
      publish(health);
    }

    // Let StrictMode dispose its trial effect before issuing an uncancellable Wails request.
    void Promise.resolve().then(poll);
    const interval = setInterval(poll, REFRESH_MS);
    return () => {
      disposed = true;
      clearInterval(interval);
      clearTimeout(expiry);
    };
  }, [session, initial]);

  return snapshot?.session === session ? snapshot.health : initial;
}
