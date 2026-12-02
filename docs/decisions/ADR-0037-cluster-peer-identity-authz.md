# ADR-0037: Per-call peer-identity авторизация в cluster mTLS

- **Статус:** Accepted
- **Дата:** 2026-06-26

## Контекст

Security-review ([отчёт](../reports/security-review-2026-06-26.md), находки **H-2** и **M-4**)
показал плоскую модель доверия в межнодовом gRPC ([ADR-0027](ADR-0027-multi-region-control-agent-split.md)).

Оба cluster-сервера используют `tls.RequireAndVerifyClientCert` против **единого общего CA**
(`internal/cluster/tlsconfig.go`), но **ни одного per-call чека идентичности пира нет**: авторизация
= «держит *валидный* CA-leaf», а не «именно тот пир, что ожидает этот RPC». `cmd/clustercerts`
выписывает каждый leaf с **обоими** EKU (`ServerAuth`+`ClientAuth`). Следствия:

- **H-2:** компрометация ключа одной ноды (EU-агент торчит `:9091` в интернет) даёт доступ ко всему
  флоту — leaf одной ноды может выдать себя за любую к любому серверу.
- **M-4:** `ControlService` берёт `NodeId`/`ServerId` из **тела запроса**, не из аутентифицированного
  пира → нода-самозванец может: heartbeat'ить/watch'ить как чужая нода (раскрытие спеков с
  `SftpPasswordHash`), переписать `addr` чужого сервера (угон игрового трафика), пометить чужие
  серверы hibernated (DoS).

Identity-факты (по [phase-c](../superpowers/specs/2026-06-19-multi-region-phase-c-design.md)):
leaf **CN = node ID** (`clustercerts -name`): control-leaf CN=`na-control`, EU-leaf CN=`eu-1`.
Агент сам шлёт `NodeId = cfg.NodeID = eu-1`. Важно: `peerServerName` пинит **SAN** (`na.truetick.gg`),
который **≠ CN** control-leaf — потому для NodeService нужен явный CN, а не PeerServerName.

## Решение

Извлекать verified peer CN (`PeerCN(ctx)` ← `peer.FromContext` → `VerifiedChains[0][0].Subject.CommonName`)
и привязывать к нему каждый чувствительный вызов. Два слоя:

### ControlService (на control, дайлится агентами) — per-RPC привязка (закрывает M-4)
- `Heartbeat`: `req.NodeId == PeerCN` (нода heartbeat'ит только как себя); плюс per-container фильтр —
  `SetState` лишь для контейнеров, чей сервер принадлежит `PeerCN`-ноде (не трогаем чужие).
- `WatchServers`: `req.NodeId == PeerCN` (нельзя стримить чужие спеки с SFTP-хешами).
- `ReportState` / `AuthorizeWake`: целевой сервер по `src.GetServer` должен быть на `PeerCN`-ноде.

**Intrinsic, без нового конфига и без риска для прода:** проверка `req.NodeId == PeerCN` опирается на
конвенцию CN=nodeId (eu-1==eu-1). **Enforce-when-present**: пустой CN (нет mTLS — только unit-тесты)
пропускается; в проде cluster-сервер всегда даёт verified CN (`RequireAndVerifyClientCert`).

### NodeService (на агенте, дайлится control) — блокетная проверка (закрывает H-2)
Весь сервис — только для control. gRPC-интерцептор (unary+stream) отклоняет вызов, если verified CN
≠ `cfg.Cluster.ControlCN` (CN control-leaf, напр. `na-control`).

**Fail-open-when-unset:** пустой `controlCN` → проверка ОТКЛЮЧЕНА (warning на старте), чтобы
не сломать уже живой EU-бокс (у него `controlCN` ещё не задан). После деплоя оператор выставляет
`cluster.controlCN: na-control` в agent-конфиге → проверка включается. До этого — поведение как было
(нет регресса).

## Последствия

- `internal/clustersvc/authz.go`: `PeerCN`, `requireClaimedNode`, `NodeAuth{Unary,Stream}Interceptor`.
- Привязки в `controlserver.go` (4 RPC); интерцепторы на `nodeSrv` в `agent.go`; config `cluster.controlCN`.
- **Операторский шаг (post-deploy):** добавить `cluster.controlCN: "na-control"` в живой
  `config.agent.yaml` EU-бокса, иначе NodeService-слой остаётся выключенным (warning в логах).
- **M-11 (ротация/отзыв) — закрыт минимально:** `cmd/clustercerts -days` (конфигурируемый срок leaf, деф. 90 в скрипте) + `scripts/rotate-cluster-certs.sh` (полная ротация CA+leaf = отзыв, т.к. CRL/OCSP нет) + runbook ([eu-box-setup-guide](../ops/eu-box-setup-guide.md)). Не сделано (бэклог): автоматизированный re-issue (ACME-стиль) и split-CA по ролям — отдельная задача при росте флота.

## Альтернативы (отвергнуты)

- **Split CA (control-CA / node-CA) + per-role EKU** — чище, но требует перевыпуска всех сертов и
  оркестрации ротации на живых боксах. Привязка по CN даёт тот же эффект авторизации меньшей кровью;
  split CA — кандидат на будущую ротацию (M-11).
- **Доверять `req.NodeId` как сейчас** — статус-кво, и есть сама уязвимость.

## Ссылки

- [Security-review 2026-06-26](../reports/security-review-2026-06-26.md) — H-2, M-4.
- [ADR-0027](ADR-0027-multi-region-control-agent-split.md) — control/agent split, единый CA.
