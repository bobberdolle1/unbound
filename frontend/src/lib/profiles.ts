export const customProfileName = 'Custom Profile';

const sections = ['Избранное', 'Универсальные', 'Для отдельных сервисов', 'Автоматические', 'Альтернативные', 'Свои и дополнительные'] as const;
type Section = (typeof sections)[number];
type Guide = [section: Section, hint: string, macHint?: string];

// Only annotate exact provider IDs. A saved Strategy Lab result can have an arbitrary name.
const guides = new Map<string, Guide>([
  ['Recommended (hostfakesplit)', ['Универсальные', 'Начните с этого варианта для сайтов, YouTube и Discord.']],
  ['Universal 2026 (All-in-One)', ['Универсальные', 'Отдельные правила для YouTube, Discord, Telegram и соцсетей.']],
  ['Ultimate Bypass (Multi-Strategy)', [
    'Универсальные',
    'Для сайтов, мессенджеров и голосовых звонков.',
    'Для сайтов через SOCKS5 по TCP. Не обрабатывает QUIC.',
  ]],
  ['Standard HTTPS/QUIC', ['Универсальные', 'Только HTTPS и QUIC на порту 443.', 'Только HTTPS по TCP, без обработки QUIC.']],
  ['Games & Steam (Game Filter)', ['Для отдельных сервисов', 'Для игровых серверов и Steam по списку IP-адресов.']],
  ['Discord Voice Optimized', ['Для отдельных сервисов', 'Для голосовых каналов Discord и подключения к сервису.']],
  ['Discord TCP Bypass (Web / Gateway)', ['Для отдельных сервисов', 'Для чатов и веб-версии Discord, без голосовых каналов.']],
  ['YouTube QUIC Aggressive', [
    'Для отдельных сервисов',
    'Для видео YouTube с усиленной обработкой QUIC.',
    'Как Ultimate Bypass: только TCP, без обработки QUIC.',
  ]],
  ['Telegram API Bypass', ['Для отдельных сервисов', 'Для соединений с серверами Telegram.']],
  ['Adaptive (Experimental)', ['Автоматические', 'Экспериментальный режим: меняет метод после повторных сбоев.']],
  ['AutoHostlist (Dynamic Detection)', ['Автоматические', 'При повторных сбоях добавляет домен в список обхода.']],
  ['HTTP + HTTPS Split', ['Альтернативные', 'Разделяет запросы HTTP и HTTPS, не затрагивая QUIC.']],
  ['Alternative 1 (multisplit)', ['Альтернативные', 'Делит начальный запрос на части.']],
  ['Alternative 2 (fake TLS)', ['Альтернативные', 'Добавляет ложные запросы TLS и меняет порядок фрагментов.']],
  ['Alternative 3 (multisplit SNI)', ['Альтернативные', 'Разделяет запрос по имени сайта в TLS.']],
  ['Advanced 1 (hostfakesplit + MD5)', ['Альтернативные', 'Те же правила, что у Recommended.']],
  ['Advanced 2 (fake blob + seq)', ['Альтернативные', 'Отправляет ложные пакеты TLS с изменённой нумерацией.']],
  ['Advanced 3 (fakedsplit)', ['Альтернативные', 'Сочетает разделение запроса с ложными фрагментами.']],
  ['Advanced 4 (fake TLS variant)', ['Альтернативные', 'Те же правила, что у Advanced 2.']],
  ['Advanced 5 (alternative fake)', ['Альтернативные', 'Те же правила, что у Advanced 2.']],
  [customProfileName, ['Свои и дополнительные', 'Использует ваш скрипт из конструктора Lua.']],
]);

interface ProfileRow {
  name: string;
  hint?: string;
}

export function groupProfiles(profiles: ReadonlySet<string>, favorites: readonly string[], platform: string) {
  const groups = new Map<Section, ProfileRow[]>();
  for (const section of sections) groups.set(section, []);

  for (const name of profiles) {
    const guide = guides.get(name);
    const section = favorites.includes(name) ? 'Избранное' : guide?.[0] ?? 'Свои и дополнительные';
    const hint = platform === 'darwin' ? guide?.[2] ?? guide?.[1] : guide?.[1];
    groups.get(section)?.push({ name, hint });
  }
  return groups;
}
