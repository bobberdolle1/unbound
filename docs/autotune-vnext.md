# AutoTune vNext

AutoTune vNext is the primary evidence-driven, bounded StrategyIR product flow. Named profile selection is available in the same dialog, including on macOS.

## Legacy and vNext

Named profile selection (`--autotune`) stops at a healthy TLS baseline (`no_action_needed: true`, no winner). Otherwise a candidate must recover at least one target, meet the minimum success threshold and lose no previously reachable target. On Windows identical argument lists are measured once; all profile names remain selectable. A baseline without the UNBOUND engine still uses the current route, including any external VPN.

vNext starts with explicit target evidence and only considers caller-supplied, validated StrategyIR candidates that Planner marks `ELIGIBLE`. It does not enumerate the legacy profile catalog, infer semantics from profile names, or treat a successful HTTP request alone as a bypass result.

```mermaid
flowchart LR
  O[Observatory] --> A[Attribution]
  A --> P[Planner]
  P --> F[Compile and host preflight]
  F --> E[Same-edge controlled A/B]
  E --> AB[Attribution A/B]
  AB --> S[Safety policy selection]
```

## V2.1 observatory evidence

V2.1 adds additive, versioned `ProbeSpec` and `EvidenceRecord` contracts around the existing `ObservationResult`; it does not alter V1 attribution, Planner eligibility, controlled A/B execution, or managed lifecycle. TCP/HTTPS evidence is implemented through the current observer. QUIC and UDP remain explicit unsupported measurements. See [V2.1 observatory evidence](observatory-evidence-v2.md) for contract, privacy, transfer, and terminology limits.

## Controlled experiment

The request explicitly supplies a target, optional protected controls, StrategyIR candidates, backend, scope snapshot, network label, evidence options, and a policy. The policy has explicit defaults for candidate count, total duration, and per-observation timeout.

Initial direct discovery may resolve normally. Once it chooses an edge, every candidate comparison pins direct-before, active, and direct-after observations to that exact resolved IP. TLS SNI stays the hostname and HTTP Host stays the original authority. A different edge, address family, target, protocol, or incompatible network context is `INCONCLUSIVE`, not a candidate failure.

A candidate is `VERIFIED_FIXED` only when all of these hold:

1. direct-before fails;
2. the active candidate path succeeds;
3. direct-after fails again;
4. Attribution can make the same-edge `FIXED_BY_PROFILE` comparison;
5. no healthy protected control breaks while the candidate is active; and
6. lifecycle cleanup succeeds.

`ELIGIBLE` means structurally applicable, not effective. `VERIFIED_FIXED` applies only to the tested edge and context, not a service universally. `SELECTED` means the deterministic safety-first policy chose one verified candidate; it does not activate it permanently.

## Bounded current service scope

Production vNext resolves a fresh, normalized target hostname into a deterministic snapshot of at most eight exact A/AAAA endpoints. Duplicate addresses are removed, addresses are ordered by family then numeric address, and empty, malformed, or over-limit results fail closed; the implementation never truncates a DNS answer set.

The snapshot is ephemeral. It is neither persisted in managed intent nor retained as restart authority, and history cannot validate a newly observed address. Candidate evidence probes every current endpoint independently: direct-before, one bounded active phase over the complete exact set, protected-control validation, direct-after, then aggregate classification. `SERVICE_SCOPE_VERIFIED_FIXED` requires every directly failing endpoint to be fixed, every directly reachable endpoint to remain reachable, no regression or inconclusive endpoint, at least one fixed endpoint, successful controls, and restoration.

Apply resolves again immediately. A current scope may be a subset of the short-lived validated scope, but any new endpoint returns `SERVICE_SCOPE_CHANGED_REVALIDATION_REQUIRED`; it is never captured automatically. Managed health compares fresh DNS only to the active capture scope, not the larger original validation grant, before bounded exact-edge active observations. An edge validated by the experiment but absent at Apply therefore requires fresh revalidation if it reappears. Windows renders only exact address alternatives in the WinDivert filter; Linux nft mode uses one executor-owned ephemeral table with exact family rules and refuses multi-edge iptables capture.

## Bounded validated service graph

Single-host service scope связывает один нормализованный target с одним ограниченным exact DNS scope и одной validated strategy. Исследование Phase 4 доказало, что для сервиса этого недостаточно: связывание доказанной стратегии только с ENTRY host не влияет на доставку MEDIA, потому что authority стратегии host-scoped. Каждый активный service host требует собственной exact binding и независимой свежей DNS authority.

Сервисный граф — это небольшой явный набор host nodes. Каждый node независимо владеет: нормализованным exact hostname, ролью, собственным свежим ограниченным DNS scope, validated strategy binding и состоянием валидации. Узлы не могут читать scope или результат валидации друг друга; scope node обязан совпадать с его own target.

Границы жёсткие и не усекаются: `MaxServiceScopeEdges = 8` на hostname и `MaxServiceGraphHosts = 4` на граф. Четыре — evidence-backed консервативное значение, покрывающее наблюдавшуюся форму (ENTRY, возможная API-зависимость, один-два dynamic media host). Переполнение графа или node scope — fail closed, а не молчаливое усечение.

Роль node не создаёт packet authority и не даёт валидации. `DISCOVERED` означает лишь, что node предоставлен вызывающим кодом, и не несёт никакой authority. `VALIDATED` означает, что именно этот target прошёл текущий контролируемый эксперимент. `ACTIVE` — что validated node реально связан в действующем capture. `NEEDS_REVALIDATION` — fail-closed состояние, а не более мягкий успех. Discovery в этой модели не реализован: production API принимает явные nodes от доверенного кода.

Ревалидация асимметрична и следует принципу `IsSubsetOf`. Исчезающие адреса безвредны. Всё, что расширяет capture или появляется без собственной валидации, требует свежего эксперимента: `NEW_EDGE`, `NEW_NODE`, `NODE_DISAPPEARED` для required node, `NODE_REAPPEARED_UNVALIDATED`, `TARGET_CHANGED`, `STRATEGY_CHANGED`, `NODE_NOT_ACTIVE`. Node, вернувшийся после исчезновения, никогда не считается доверенным автоматически, и исчезнувший node никогда не подменяется другим host.

Одна стратегия может быть связана с несколькими hosts независимо — это доказанный случай Phase 4, где ENTRY и MEDIA использовали один и тот же template. Для сравнения template используется `StrategyTemplateIdentity`, игнорирующий host binding: canonical `Fingerprint` включает host selector, поэтому он остаётся execution identity и не годится для ответа на вопрос «это тот же template?». Разные стратегии на разных nodes архитектура допускает для общности, но текущие доказательства такой потребности не создают.

Capture рендерится только из ACTIVE nodes. Активный capture graph — это подмножество validated/experiment graph, и ничего выведенное из него не авторизует более широкий набор позже: node, проверенный экспериментом, но не активированный Apply, не считается разрешённым. Каждая section должна нести ровно один exact host selector собственного node; section с wildcard, host list, ipset или capture-level аргументом отвергается. Union filter строится только из validated exact addresses, TCP/443, без CIDR, без suffix-derived диапазонов и без wildcard. Никакой pattern не создаёт authority.

Ни один remote IP, DNS scope, apply token, PID, filter или argv не персистится. Долговременная проекция графа содержит только логические node identities, роли, requiredness, состояния валидации и strategy/template identity. При restart каждый node разрешается заново; сохранённые адреса не воспроизводятся. История не может создать node, провалидировать адрес или авторизовать Apply.


Исполнение графа следует тем же правилам. Эксперимент бюджетирован: **одна** активация покрывает весь граф, а не по одной на каждый edge. Последовательность — direct-before по точным адресам всех nodes, одна активация графа, active-обследования всех nodes, protected controls с пином на baseline edge, деактивация, direct-after, затем restore и его верификация. Доказательство остаётся атрибутируемым per node. Граф получает положительный исход только когда нет регрессии node, нет inconclusive required node, есть хотя бы один фактически исправленный сбой, все required nodes валидны, controls здоровы и состояние восстановлено.

Apply переразрешает **каждый** node и отказывает до любой мутации машины при новом адресе, новом node, исчезновении required node, пустом validated graph, неподдерживаемом capture или section, не привязанной в точности к своему host. Capture выводится только из ACTIVE nodes свежепереразрешённого графа, поэтому node, проверенный экспериментом, но не активированный Apply, не авторизуется более широким grant'ом.

Managed health графа сравнивает свежее состояние с **фактическим активным capture graph**, а не с большим grant'ом, и использует тот же словарь состояний, что и однохостовый путь: `HEALTHY`, `NEEDS_REVALIDATION`, `FAULT`. Мёртвый owned process — это lifecycle `FAULT`, а не сетевое условие, и имеет приоритет над триггером ревалидации. Сбой резолвера fail-closed'ится в ревалидацию, а не объявляется здоровьем.

Полная эффективность YouTube по-прежнему **не установлена**: browser discovery authority для web/SABR player остаётся нерешённым, поэтому автоматическое обнаружение media host не реализовано и является отдельной миссией.

## Gates and policy

Planner is the only eligibility authority. The core recompiles an eligible StrategyIR candidate and fails closed if its compile status, backend, or fingerprint disagrees with Planner. A narrow host-preflight boundary checks factual runtime readiness, including logical assets and capture requirements, without making a network-effectiveness probe.

Only verified candidates enter selection. Order is deterministic and safety-first: target-only, non-experimental, Steam-safe, non-target-TLS-safe, lower declared aggressiveness, then stable ID/fingerprint. Latency is observational only and is never a winner criterion. Duplicate fingerprints run once. `MaxCandidates` counts candidates that reach direct-before experiment execution; compile, trusted-asset materialization, and host-preflight rejections do not consume it. Candidates outside the configured budget are recorded as `NOT_RUN_BUDGET`.

## Transactional machine state

An executor owns platform mutation. The core requires snapshot, direct-state establishment, activation and verification, deactivation, restoration, and restoration verification. A candidate session owns exactly one bounded `Deactivate` call after `Activate` is attempted, even when activation partially fails or the experiment context is cancelled. A teardown failure retains the owned candidate record; restore retries cleanup and restoration verification fails until process and capture absence are factually audited. Any activation, verification, teardown, or direct-state re-establishment failure is terminal: no later candidate executes, and final restore still runs. Cancellation enters cleanup. Result precedence is `STATE_RESTORE_FAILED`, then `LIFECYCLE_FAILED`, then `CANCELLED`; `PREFLIGHT_FAILED` describes runs where no candidate reached execution because preflight rejected them. A failed restore or failed restoration audit is never reported as `StateRestored=true`.

## Exact execution boundaries

The executor receives the compiler's materialized `EngineArgv`, structured `CapturePlan`, and resolved trusted asset handles. StrategyIR contains logical IDs only. The closed resolver supplies each typed asset's opaque `EngineValue`; materialization substitutes exact `${asset:<id>}` tokens without shell parsing, environment expansion, or argv concatenation. Every token must resolve to the compiler-required kind (`BLOB_SYMBOL`, `HOSTLIST_FILE`, `IPSET_FILE`, or `AUTO_HOSTLIST_FILE`), and no unresolved token reaches an exact platform plan.

Linux keeps NFQUEUE capture separate from `nfqws2` engine argv; `--wf-*` cannot leak into Linux engine arguments and generic legacy capture widening is prohibited. A Linux physical adapter creates a randomly named owned `ip`, `ip6`, or mixed-family `inet` NFQUEUE table with exact outbound TCP address rules, uses a random unclaimed queue in the 40000–59999 range, verifies every owned family rule's exact addresses, TCP ports, mark exclusion, queue, bypass, and marker before observing traffic, and removes that owned table before restoration. Rule ownership is recorded immediately after installation, before `nfqws2` start. A process start, early exit, verification, or activation-context failure runs bounded uncancelled rollback; a failed rule deletion remains tracked for restore retry. Iptables ownership discovery includes both `iptables` and `ip6tables` when present; queue ownership uses exact NFQUEUE syntax and the nfnetlink queue registry when available. The rule is created by one nft batch, and cleanup verifies exact absence rather than trusting a command return. Mark exclusion and `queue-bypass` prevent recursive interception and fail open on a stale rule. `nfqws2` runs in an owned process group with Linux parent-death `SIGTERM`.

Windows derives a raw WinDivert filter from the factual target edge plus the compiled address family and ports; it does not resolve DNS during activation. The typed `CapturePlan` remains the semantic capture direction authority. Since `--wf-raw-filter` is ANDed with the WinDivert constructor, its TCP endpoint guard includes exact outbound destination and inbound source endpoint forms so constructor-required SYN+ACK, FIN, and RST traffic is preserved without broadening to another edge or port. A spawned PID is recorded before job attachment; attachment failure uses bounded teardown and retains the PID if exit cannot be proven. The adapter drains stdout and stderr after the canonical `windivert initialized. capture is started.` readiness marker, and attaches the owned `winws2` process to a `KILL_ON_JOB_CLOSE` job object. Ownership is cleared only after an actual process-exit audit. Candidate execution inherits the caller experiment deadline; bounded timeouts apply only to teardown. Physical vNext target guards support TCP only. Neither adapter uses the legacy provider's broad capture defaults for a vNext candidate.

Both adapters use only extracted, hash-verified product assets and the pinned engine hash. Their host preflight fails closed for missing privilege, asset identity failure, missing capture tooling, timestamp requirements, ownership collision, or an already-active vNext process. Lifecycle logs contain only experiment identity, backend, strategy/fingerprint, selected edge, lifecycle phase, PID, and bounded failure detail; they exclude URLs, headers, credentials, packet data, and unrelated process listings.

macOS tpws uses SOCKS. The default direct Observatory dialer does not prove it traversed SOCKS, so vNext marks macOS tpws experiment measurement as `MEASUREMENT_PATH_UNSUPPORTED` until an explicit provider-neutral SOCKS-aware Observatory connector exists. It does not rely on a system proxy.

## Product activation

**Автоподбор стратегии** opens a single dialog. **Подобрать готовый профиль** runs the named profile benchmark. Existing legacy settings and startup profiles are not interpreted as StrategyIR state.

`--autotune-vnext --service-preset youtube` previews the graph, restores the prior state and reports `strategy_id` on verified improvement. Pass that ID with `--apply-service-strategy ID --run-duration 5m` to repeat validation and temporarily run only this candidate. Temporary activation requires no saved managed strategy. After successful rollback the CLI reports `applied: false`. In the GUI, **Перепроверить и применить стратегию** revalidates before saving the selection.

An experiment can issue an in-memory, random, single-use Apply capability only when its final result is `COMPLETED_SELECTED`, `state_restored=true`, and the selected candidate itself is `VERIFIED_FIXED`. The capability identifies backend-owned logical target, strategy ID, fingerprint, backend, and expiry. The UI never supplies executable arguments, capture filters, target edge, backend, strategy ID, or fingerprint as Apply authority.

Apply rebuilds the production catalog for the normalized hostname, requires the stored ID and canonical fingerprint to match, takes a new runtime snapshot, observes a fresh concrete edge, reruns Planner eligibility, compiles and preflights trusted assets, then verifies target and protected control while active. Failure cleanup reports `STATE_RESTORE_FAILED` rather than `NOT_APPLIED` when direct restoration cannot be proven. If persistence fails after activation, bounded revert either proves direct state and returns `PERSISTENCE_UPDATE_FAILED`, or retains ownership and reports `STATE_RESTORE_FAILED`.

Explicit Revert and manual legacy takeover deactivate, restore, verify, then clear managed intent. Application shutdown and bounded active-health revalidation use the distinct suspend path: they deactivate, restore, verify, and retain intent. Health checks resolve the target's current edge and family without pinning to the retained capture edge; any drift or failure requires bounded revalidation. Revalidation restores direct state, runs fresh direct evidence and Planner verification, then reapplies only the saved strategy with a newly compiled exact-edge guard. They require consecutive failures, perform at most two bounded recovery attempts, then suspend rather than leave an active candidate unmonitored. They never select another candidate or rotate a legacy profile.

If restore or restore verification fails, the managed activation remains owned in memory and status remains `STATE_RESTORE_FAILED` with `active=false` until a retry proves restoration. The UI and tray must not render that retained ownership as a healthy active strategy.

Managed intent is stored atomically in `autotune_vnext_state.json` as schema version, logical target, strategy ID, fingerprint, backend, and save time. It contains no argv, filter, process ID, queue, asset path, token, or resolved edge. A present managed intent owns startup revalidation over legacy `AutoStartProfile`; legacy startup runs only when no managed intent exists. Startup rebuilds the catalog and repeats bounded verification; direct health produces `SAVED_NOT_CURRENTLY_NEEDED`, and stale catalog or persistence outcomes remain factual dormant states.

The primary screen and tray report managed StrategyIR state separately from legacy profile names. A managed active state remains active even when the legacy ProviderManager is intentionally stopped; the UI exposes managed disconnect through Revert. The tray opens the primary vNext target-selection UI. macOS keeps the factual `MEASUREMENT_PATH_UNSUPPORTED` limitation; no managed vNext activation is synthesized there.

Hermetic tests exercise the direct-fail / active-pass / direct-fail / control-pass sequence and lifecycle failure paths. Windows real-world probe-path evidence exists for the tested network's current bounded `www.youtube.com` scope; it does not establish a full YouTube service graph or universal effectiveness.

## V2.4 closed-loop recommendation

The product loop is `OBSERVE -> DIAGNOSE -> STRUCTURAL PLAN -> HISTORY-ASSISTED ORDER -> ACT -> VALIDATE -> REMEMBER -> REVALIDATE`. Product-owned fixed HTTPS `ProbeSpec` contracts produce fresh redacted baseline evidence and a V2.2 diagnosis before Planner and before the optional advisor runs. Missing or invalid V2 evidence falls back to the existing V1 safety-first experiment order with a factual limitation; it never weakens V1 execution gates.

Dependency graph: the product owns probe contracts, ledger file I/O, and the adapter; it injects a narrow advisor into `engine/autotunevnext`. The core owns fresh observation, attribution, diagnosis construction, Planner invocation, advisor-output validation, bounded execution, and restoration. `engine/recommendation` is pure and consumes diagnosis, Planner metadata, and ledger compatibility matches. `engine/outcomeledger` still imports AutoTune's outcome enum, but AutoTune never imports ledger or recommendation, so no import cycle exists.

Planner remains the sole structural eligibility authority. The pure recommendation layer can only reorder the exact current `ELIGIBLE` fingerprint set, and AutoTune rejects malformed, future-schema, duplicate, unknown, non-eligible, or diagnosis/planner-mismatched advisor output. Rejection falls back to V1 safety order. Recommendation cannot alter `MaxCandidates`, duration, timeouts, current DNS/edge discovery, capability checks, host preflight, direct-before/active/direct-after validation, controls, restoration, or current-result selection.

Only `COMPATIBLE` outcome-ledger matches may influence order. Recent compatible verified results may promote and recent compatible `STILL_FAILING` or `REGRESSION_OBSERVED` results may demote; neither grants eligibility or permanently excludes a candidate. Current fresh validated evidence remains authoritative. The product now produces the local network context key, the backend implementation fingerprint and the capability fingerprint for every run; see [AutoTune vNext history identities](autotune-vnext-history-identities.md). Only a genuinely unavailable identity is reported as `CONTEXT_IDENTITY_UNAVAILABLE`, `BACKEND_IDENTITY_UNAVAILABLE` or `CAPABILITY_IDENTITY_UNAVAILABLE`, and no identity failure blocks a fresh measurement. It does not synthesize a network identity.

`HISTORY != ELIGIBILITY`. `HISTORY != VERIFIED_FIXED`. `HISTORY != APPLY_PERMISSION`. `HISTORY != SAVED_EDGE`. `CURRENT_VALIDATION > HISTORICAL_SUCCESS`.

The product loads `autotune_vnext_outcomes.json` separately from managed intent. Empty history is neutral; corrupt or unsupported history is unavailable and does not block a fresh run. Current outcome persistence is atomic and uses diagnosis evidence plus separate redacted direct-before/active/direct-after validation evidence. A write failure only reports `HISTORY_PERSIST_FAILED`; it does not change the current outcome or Apply authority. Explicit Revert still clears only managed intent; Suspend retains it, and neither deletes outcome history.
