export const positions = { '1': 'После 1-го байта', '2': 'После 2-го байта', host: 'Перед именем хоста (SNI)' };
export const packets = { none: 'Не отправлять', fake_default_tls: 'TLS ClientHello', tls_rnd: 'TLS ClientHello · случайные данные' };
export const modifiers = { none: 'Без изменений', badsum: 'Неверная контрольная сумма', tcp_md5: 'Опция TCP MD5' };

export type LuaConfig = {
  pos: keyof typeof positions;
  fakeBlob: keyof typeof packets;
  fool: keyof typeof modifiers;
  ttl: number;
};

export const defaultLuaConfig: LuaConfig = { pos: '1', fakeBlob: 'none', fool: 'none', ttl: 0 };

// The Windows provider calls multisplit only, for TLS ClientHello over TCP/443.
// A fake must not leak its blob, TTL or checksum options into the real split.
export function generateLuaCode({ pos, fakeBlob, fool, ttl }: LuaConfig): string {
  if (!Object.hasOwn(positions, pos) || !Object.hasOwn(packets, fakeBlob) || !Object.hasOwn(modifiers, fool)
    || !Number.isInteger(ttl) || ttl < 0 || ttl > 12 || (fakeBlob === 'none' && (ttl !== 0 || fool !== 'none'))) {
    throw new Error('Недопустимые параметры Lua');
  }
  const args = [`blob = "${fakeBlob}"`];
  if (fool === 'badsum') args.push('badsum = true');
  if (fool === 'tcp_md5') args.push('tcp_md5 = ""');
  if (ttl) args.push(`ip_ttl = ${ttl}`, `ip6_ttl = ${ttl}`);
  const send = fakeBlob === 'none' ? '' : `  desync.arg = { ${args.join(', ')} }
  fake(ctx, desync)
  desync.arg = args
`;
  return `-- UNBOUND Lua: pos=${pos}, fake=${fakeBlob}, modifier=${fool}, ttl=${ttl}
local split = multisplit
function multisplit(ctx, desync)
  local args = desync.arg
${send}  args.pos = "${pos}"
  return split(ctx, desync)
end
`;
}

// Never replace a hand-edited body just because its header still looks generated.
export function parseLuaCode(code: string): LuaConfig | null {
  const match = /^-- UNBOUND Lua: pos=(\w+), fake=(\w+), modifier=(\w+), ttl=(\d+)\r?\n/.exec(code);
  if (!match) return null;
  const config = { pos: match[1], fakeBlob: match[2], fool: match[3], ttl: Number(match[4]) } as LuaConfig;
  try {
    return generateLuaCode(config) === code.replace(/\r\n/g, '\n') ? config : null;
  } catch {
    return null;
  }
}
