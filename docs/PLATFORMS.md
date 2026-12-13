# Supported platforms and acceptance matrix

UNBOUND uses distinct bypass mechanisms on the three desktop platforms. Profiles and capabilities are not interchangeable across operating systems.

## Authoritative physical acceptance matrix

Lab cycle: **2026-09-22–2026-09-23**. Each result used a dedicated lab target, one owned candidate at a time, and before/after cleanup evidence. It records dataplane/lifecycle acceptance, not a guarantee that every service is reachable from every provider edge.

| Target | Runtime path | Physical dataplane | Scope and network context |
| --- | --- | --- | --- |
| `windows/amd64` | WinDivert + `winws2.exe` | **PASS** | Dedicated Windows lab. Engine lifecycle and cleanup passed. The YouTube service/strategy case is tracked separately; it does not downgrade platform dataplane acceptance. |
| `linux/amd64` | NFQUEUE + `nfqws2` | **PASS** | Dedicated Linux lab (2026-09-29, Ubuntu 24.04 LTS, kernel 6.8.0). Extracted tar.gz package verification, nftables lifecycle, packet path counters, clean stop/SIGTERM/SIGINT, failure rollback, second run, and foreign sentinel safety passed. |
| `darwin/arm64` | Universal `tpws --socks` + system SOCKS | **PASS** | macOS 27.0 on Apple M1. Local SOCKS dataplane, lifecycle, and exact proxy-state restoration passed. |
| `darwin/amd64` | Same Universal `tpws` artifact | **NOT VERIFIED** | Universal x86_64 slice and build are verified, but no physical Intel macOS acceptance was run. |

`PLATFORM_DATAPLANE_READY=YES`

Windows YouTube evidence from 2026-09-22 resolved `www.youtube.com` to Google edge `142.251.152.4:443`: TCP passed, while direct, current Recommended, and exact published v0.6.9 Recommended runs failed at TLS/HTTP. Classification: `CURRENT_NETWORK_EDGE_OR_STRATEGY_MISMATCH`. See [`observatory-handoff.md`](observatory-handoff.md).

| Платформа | Движок / перехват | Релизный формат | Поддерживаемый трафик |
|-----------|-------------------|-----------------|------------------------|
| 🪟 **Windows 10/11 x64** | Zapret 2 `winws2.exe` + WinDivert | Wails GUI + CLI | TCP и UDP/QUIC согласно профилю |
| 🐧 **Linux amd64** | Zapret 2 `nfqws2` + NFQUEUE | **EXPERIMENTAL** CLI `tar.gz` (`unbound-v0.10.0-linux-amd64.tar.gz`) | TCP и UDP/QUIC согласно профилю |
| 🍎 **macOS 11+ Intel/Apple Silicon** | Zapret `tpws --socks` + system SOCKS | Universal Wails GUI + CLI | TCP only |

---

## 🪟 Windows

**Требования:** Windows 10/11 x64, WebView2 для GUI и права администратора для WinDivert.

- Встроенный `winws2.exe` перехватывает трафик через драйвер WinDivert.
- Доступны нативные Lua-профили Zapret 2, включая отдельные TCP и UDP/QUIC-фильтры.
- GUI, CLI, Control Center, Task Scheduler autostart и `.cmd`-запускатели входят в релиз.
- GUI при необходимости сам запрашивает UAC. Консольные команды запускаются без принудительного UAC: `--version`, `--list-profiles` и `--test` работают без повышения, а запуск движка/Control Center/управление службой требует уже повышенный терминал или комплект `.cmd`-запускателей.
- Microsoft Defender может эвристически блокировать неподписанные сетевые инструменты. Исключение добавляется только явным действием пользователя; это не цифровая подпись и не гарантия доверия.
- Bounded service graph на Windows рендерит **один** process-global `--wf-raw-filter` над union точных validated адресов всех ACTIVE nodes плюс отдельную host-scoped Zapret2 section на каждый node, разделённую `--new`. Filter ограничен TCP/443 и содержит только точные адреса: без wildcard, без CIDR, без ASN/IPSet и без диапазонов, выведенных из суффикса домена. Section, несущая host list, ipset или capture-level аргумент, отвергается.

## 🐧 Linux

**Требования:** `x86_64` Linux, ядро с `NFQUEUE`, root для перехвата и `nft`; `iptables` используется как fallback там, где его поддерживает runtime.

- Релиз `v0.8.0` — первый, выпускающий **EXPERIMENTAL** CLI-архив `linux/amd64` в `tar.gz`. Wails GUI, `linux/arm64` и distro package formats в этот target не входят.
- Упакованный `nfqws2` создаёт NFQUEUE-процесс, а UNBOUND устанавливает изолированные правила `nftables` с фолбэком на `iptables`. Перед запуском CLI проверяет `BUNDLE_SHA256SUMS.txt`.
- 2026-09-29 на выделенном хосте (`DEDICATED_BARE_METAL`) подтверждены жизненный цикл `nfqws2`/NFQUEUE, продвижение счётчиков правил, штатная очистка (SIGTERM/SIGINT), откат при сбое, второй запуск и сохранность сторонних правил. Непривилегированные команды `--version`, `--help`, `--list-profiles --json` и `--test` не требуют перехвата; запуск профиля требует root.
- Архитектура Linux-бинарника впервые выходит в `v0.8.0`; на дату подготовки релиза архив ещё не собран и не опубликован. Запись физической приёмки single-host Linux-тарджета: [`release/linux-next-release-packaging.md`](release/linux-next-release-packaging.md); архивная v0.6.9: [`release/linux-v0.6.9-acceptance.md`](release/linux-v0.6.9-acceptance.md).
- Bounded service graph на Linux использует тот же exact-authority контракт: одна executor-owned `nft`-таблица с per-family правилами по точным адресам, `NFQUEUE`, mark exclusion и bypass. Смешанная семантика семейств по-прежнему проверяется после применения, а существующая верификация не ослабляется. Физическая приёмка multi-node графа на выделенном Linux-хосте **пройдена из исходного дерева релиза**: реальный `nfqws2`, реальная таблица `nft` с точным union-адресным набором, нормальная очистка, откат при сбое, второй запуск и сохранность сторонних правил. Приёмка упакованного артефакта `v0.8.0` ещё не выполнялась.

## 🍎 macOS

**Требования:** macOS 11+, права администратора только для профилей, блокирующих UDP/443 через `pf`, WebKit в составе системы.

- Universal `tpws` (`x86_64` + `arm64`) работает как локальный SOCKS4/5 TCP-прокси на `127.0.0.1:9888`; UNBOUND применяет SOCKS только к сетевому сервису активного default route.
- UNBOUND не меняет PF и не блокирует QUIC. Даже для профиля `YouTube QUIC Aggressive` на Mac обрабатываются только TCP-соединения приложений, которые используют системный SOCKS.
- Если сервис маршрута не определён однозначно или на нём уже включён другой SOCKS, запуск останавливается без подмены настроек. При остановке UNBOUND не перезаписывает новый адрес прокси, установленный пользователем.
- `tpws` не обрабатывает UDP/QUIC. Профиль `Discord TCP Bypass (Web / Gateway)` охватывает HTTPS/Gateway TCP, но не Discord voice media.
- Через системный SOCKS по-прежнему идут все соединения приложений, которые его используют. Для HTTP/HTTPS встроенные профили изменяют только трафик из списков доменов. Общие профили используют `youtube.txt`, `youtubeGV.txt`, `discord.txt`, `telegram.txt` и `other.txt`; профиль конкретного сервиса — только его списки. Другие домены проходят через SOCKS без этих изменений. Пользовательские профили задают собственные правила.
- Приложение не подписано Apple Developer ID и не notarized. После загрузки GitHub Gatekeeper может потребовать снять quarantine через включённый `fix_gatekeeper.command`; это осознанное локальное действие пользователя.

---

## Целостность и происхождение

- Zapret2 для Windows/Linux закреплён на [`v1.0.7`](https://github.com/bol-van/zapret2/releases/tag/v1.0.7), commit [`038c97e5819df10f8e8c22a2f1fffe57f2f7379b`](https://github.com/bol-van/zapret2/commit/038c97e5819df10f8e8c22a2f1fffe57f2f7379b).
- macOS `tpws` собирается как Universal (`x86_64` + `arm64`) из exact upstream commit [`d437963452674faadfd45adcd62466272b5a2fcd`](https://github.com/bol-van/zapret/commit/d437963452674faadfd45adcd62466272b5a2fcd), следующего за base tag `v72.13`; это не upstream release tag. Причина pin: upstream исправление совместимости macOS resolver stack. Не маркировать как `v72.14`.
- Полные URL, commit SHA, SHA256 исходного архива и артефакта, лицензии и список вендоренных путей находятся в [`../engine/ENGINE_PROVENANCE.json`](../engine/ENGINE_PROVENANCE.json).
- Встроенные runtime-ассеты сверяются с [`../engine/ENGINE_ASSETS.sha256`](../engine/ENGINE_ASSETS.sha256) перед привилегированным запуском. Каждый релизный архив содержит `BUNDLE_SHA256SUMS.txt`; GitHub Release содержит `SHA256SUMS.txt`.

## Ограничения поддержки

- DPI-поведение зависит от провайдера, маршрута и времени. Ни один профиль и AutoTune не гарантируют доступность конкретного сервиса.
- Secure DNS меняет системный DNS и не заменяет DPI-обход, VPN или шифрованный туннель.
- Приложение не перенаправляет трафик на серверы UNBOUND и не устанавливает Root CA.
- Android, Magisk, OpenWrt, Steam Deck, браузерные расширения, iOS/tvOS и Smart TV не входят в текущий desktop-релиз; старый код хранится в `legacy/v2.x`.
