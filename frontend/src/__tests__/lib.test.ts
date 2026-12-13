import { describe, it, expect } from 'vitest';
import { cn } from '../lib/cn';
import { formatLog } from '../lib/format';
import { defaultLuaConfig, generateLuaCode, parseLuaCode } from '../lib/lua';

describe('Frontend Lib Helpers', () => {
  describe('cn (classnames merger)', () => {
    it('should merge classnames and resolve tailwind conflicts', () => {
      expect(cn('px-2 py-1', 'bg-red-500', 'px-4')).toBe('py-1 bg-red-500 px-4');
      expect(cn('text-sm', false && 'text-lg', null, undefined, 'font-bold')).toBe('text-sm font-bold');
    });
  });

  describe('formatLog', () => {
    it('should strip STDOUT and STDERR prefixes', () => {
      expect(formatLog('[STDOUT] Engine started successfully')).toBe('Engine started successfully');
      expect(formatLog('[STDERR] Warning: low memory')).toBe('Warning: low memory');
      expect(formatLog('Normal log message')).toBe('Normal log message');
    });
  });

  describe('lua strategy builder', () => {
    it('preserves editable parameters through CRLF and rejects modified or unknown templates', () => {
      const config = { pos: 'host', fakeBlob: 'tls_rnd', fool: 'tcp_md5', ttl: 12 } as const;
      const code = generateLuaCode(config);
      expect(parseLuaCode(code.replace(/\n/g, '\r\n'))).toEqual(config);
      expect(parseLuaCode(code + 'print("custom")\n')).toBeNull();
      expect(parseLuaCode(code.replace('pos=host', 'pos=2'))).toBeNull();
      expect(parseLuaCode(code.replace('fake=tls_rnd', 'fake=constructor'))).toBeNull();
      expect(parseLuaCode('-- Params: fakeBlob=fake_default_tls, pos=1, fool=none, ttl=0\nreturn 1')).toBeNull();
    });

    it('rejects invalid limits and fake options without a fake', () => {
      for (const ttl of [-1, 0.1, 13, NaN]) {
        expect(() => generateLuaCode({ ...defaultLuaConfig, fakeBlob: 'fake_default_tls', ttl })).toThrow();
      }
      expect(() => generateLuaCode({ ...defaultLuaConfig, fool: 'badsum' })).toThrow();
    });
  });
});
