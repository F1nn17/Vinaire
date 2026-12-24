# Наблюдаемость: метрики, трассы, журналы и журнал аудита

[English](./observability.md) · **Русский**

| Сигнал | Как | По умолчанию |
|---|---|---|
| Метрики | эндпоинт Prometheus самого Vinaire на отдельном порту (`metrics.enabled`, `METRICS_ADDR`) | выкл. |
| Трассы | OpenTelemetry, OTLP/HTTP (`tracing.enabled`, `tracing.endpoint`) | выкл. |
| Журналы | структурные JSON-строки в stdout, по одной на запрос, с `request_id` (и `trace_id`, когда есть трасса) | вкл. |
| Аудит | каждое изменяющее действие: строка в stdout и файл (`audit.persistence`), см. [безопасность](./security.ru.md) | вкл. |

## Терминал ноды и алерты

При включённых метриках Vinaire отдаёт `vinaire_node_terminals_open` и `vinaire_node_terminal_slots` (по реплике),
`vinaire_node_terminal_refusals_total{reason}` и `vinaire_node_terminal_closed_total{reason}` (закрыто охранником). Причины берутся из фиксированных списков —
никогда не адрес, пользователь или слова SSH-сервера, — и каждый ряд начинается с нуля. Алерты чарта (`metrics.prometheusRule`) описаны в
[runbook](./runbook.ru.md); у каждого есть тест `promtool`, где он срабатывает, и где молчит (`scripts/test-alerts.sh`).

## Трассы

Включите `tracing.enabled: true` и задайте `tracing.endpoint` (базовый URL OTLP/HTTP коллектора, например `http://otel-collector.observability:4318`).
Один span на запрос: метод, **шаблон маршрута** (не URL — значит, без имён pod и запроса), код ответа, id запроса. Заголовки, cookie, тела и токены не
записываются никогда (`TestASpanCarriesTheRouteNotTheURLOrAnySecret`). `traceparent` от вашего Ingress продолжается (`TestAnIncomingTraceparentIsContinued`),
`tracing.sampleRatio` (по умолчанию 0,1) ограничивает объём, а строка журнала несёт `trace_id` — он связывает медленный запрос в журнале с его трассой.
При `networkPolicy.enabled` коллектор нужно разрешить в `egressAllow`: чарт сам исходящий доступ не открывает.

Не проверено: сквозной экспорт в настоящий коллектор; span охватывает HTTP-запрос, а не отдельные вызовы Kubernetes API за ним.

## Отправка журнала аудита в SIEM

Каждое действие пишется и в файл аудита, и строкой `audited action` в stdout. При нескольких репликах у каждой свой файл, поэтому
**полный журнал — это stdout каждого pod**:

- собирайте журналы контейнеров привычным агентом (Fluent Bit, Vector, Promtail, агент облака) и фильтруйте по `msg="audited action"`;
- в каждой записи отображаемое имя, устойчивый `subject` и `kubernetesUser` (см. [безопасность](./security.ru.md), строка 44) — ключуйтесь по `subject`;
- хранение задавайте в системе журналов, а не в pod: файл в pod — удобство.

Пример фильтра Fluent Bit: `[FILTER] Name grep  Match kube.*vinaire*  Regex log audited action`.

Не проверено: приём конкретным продуктом SIEM; контракт — форма строк.

## Защита журнала аудита от подделки

Каждая запись в файле аудита несёт `seq`, `prev` (хеш предыдущей записи) и `hash`. Задайте `AUDIT_CHAIN_KEY` (не короче 16 символов; в чарте — `extraEnv` с `secretKeyRef`),
чтобы цепочка стала HMAC: без ключа пересчитать её не сможет даже тот, кто правит файл. Без ключа цепочка ловит неосторожную правку, но не целенаправленную.

- В интерфейсе: Аудит → **Verify integrity**; API — `GET /api/v1/audit/verify` (право `get` на `audit.vinaire.io`). Называет первую запись, которая не сходится.
- Автономно: `AUDIT_CHAIN_KEY=… vinaire-audit-verify audit.log.2.gz audit.log.1.gz audit.log` (от старых к новым; печатает JSON; код 0 только если цепочка цела).
- У каждой реплики свой файл и своя цепочка; записи, сделанные до этой возможности, считаются *legacy* и ошибкой не являются.
- Записи, отрезанные с самого конца файла, следа в файле не оставляют: заметить это можно по строке в stdout `audit chain seq=… hash=…` в вашем SIEM.

Не проверено: смена ключа посреди журнала (старые записи станут непроверяемыми; храните старый ключ вместе со старыми файлами).
