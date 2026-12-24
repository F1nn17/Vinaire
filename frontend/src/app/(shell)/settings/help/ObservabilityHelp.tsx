"use client";

import { Code } from "./Code";

export function ObservabilityHelp() {
  return (
    <div className="flex flex-col gap-5">
      <div>
        <div className="mb-1 text-[13px] font-semibold">
          Метрики, логи и алерты
        </div>
        <div className="text-xs text-text-muted">
          Prometheus и Loki Vinaire умеет поставить одной кнопкой — страницы
          «Metrics stack» и «Logs stack» в разделе Apps; установка идёт от
          вашего имени. Если они уже есть в кластере, Vinaire находит их сама и
          ходит к ним через API-сервер Kubernetes — адрес указывать не нужно.
          Задавать адрес вручную (переменные ниже) нужно, только если стек стоит
          вне кластера или его не удаётся найти. Alertmanager Vinaire не ставит
          — только подключается к нему по адресу. Каждый из трёх настраивается
          отдельно и независимо от остальных.
        </div>
      </div>

      <div className="rounded-md border border-border bg-surface-2 p-3 text-text-muted">
        <span className="font-semibold text-foreground">Про Grafana: </span>
        Vinaire не встраивает Grafana и не подключается к ней, но у неё есть
        собственные дашборды (страница «Dashboards», см. ниже), и любой из них
        можно отдать Grafana одной кнопкой «Add to Grafana».
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Дашборды — страница «Dashboards»
        </div>
        <div className="mt-1 text-text-muted">
          Графики рисует сам Vinaire из того же Prometheus, что и вкладка
          Metrics (от вашего имени, раз в 10 секунд, окно от 15 минут до 24
          часов), — Grafana для этого не нужна. Встроенные: обзор кластера, ноды
          и нагрузка по namespace. Дашборды PostgreSQL, Redis/Valkey, MinIO и
          Keycloak появляются, только когда приложение запущено в кластере
          (Vinaire находит его по образу контейнера) или его метрики и так есть
          в Prometheus — например, база вне кластера.
        </div>
        <div className="mt-2 text-text-muted">
          Откуда берутся данные: кластер, ноды и нагрузка — из
          kube-state-metrics, cAdvisor и node-exporter (их ставит стек метрик);
          PostgreSQL — из postgres-exporter; Redis/Valkey — из redis_exporter;
          MinIO и Keycloak отдают метрики сами.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          PostgreSQL и Redis: exporter одной кнопкой
        </div>
        <div className="mt-1 text-text-muted">
          Если база найдена, а метрик у неё нет, на странице её дашборда
          появляется форма: Service, порт, пользователь и база, Secret с паролем
          — всё подставлено из того, что есть в кластере. Кнопка «Install the
          exporter» ставит exporter из Маркетплейса рядом с базой (от вашего
          имени, как любая установка из Маркетплейса). Пароль не читается и не
          вводится: exporter получает только имя Secret и ключ. Prometheus
          находит его по аннотациям на Service (стандартный стек Vinaire) или
          через ServiceMonitor (kube-prometheus-stack); примерно через минуту
          дашборд заполняется сам. Пользователь для exporter-а — лучше
          отдельный, только для чтения.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          MinIO и Keycloak: включить метрики
        </div>
        <div className="mt-1 text-text-muted">
          У них метрики встроены, ставить нечего — их нужно включить и показать
          Prometheus, где они. Vinaire не меняет уже работающее приложение,
          поэтому на странице дашборда он показывает две готовые команды с
          подставленными именами найденного экземпляра:
        </div>
        <Code>
          {`# MinIO
kubectl -n <ns> set env statefulset/<имя> MINIO_PROMETHEUS_AUTH_TYPE=public
kubectl -n <ns> annotate service <имя> --overwrite \\
  prometheus.io/scrape=true prometheus.io/port=9000 \\
  prometheus.io/path=/minio/v2/metrics/cluster

# Keycloak
kubectl -n <ns> set env statefulset/<имя> KC_METRICS_ENABLED=true
kubectl -n <ns> annotate service <имя> --overwrite \\
  prometheus.io/scrape=true prometheus.io/port=9000 \\
  prometheus.io/path=/metrics`}
        </Code>
        <div className="mt-1 text-text-muted">
          Первая команда перезапускает поды (данные не затрагиваются). Если
          приложение ставит оператор или чарт, задайте ту же переменную в его
          настройках, а не на самом workload — иначе следующая синхронизация её
          отменит. Аннотации работают с обычным чартом Prometheus; с
          kube-prometheus-stack вместо них нужен ServiceMonitor на тот же адрес
          и путь.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Свои дашборды и Grafana
        </div>
        <div className="mt-1 text-text-muted">
          «+ New dashboard» — конструктор: панели с запросами PromQL, поиск
          метрик по части имени, живой предпросмотр; встроенный дашборд можно
          скопировать и изменить. Свой дашборд хранится как ConfigMap в
          выбранном namespace (для сохранения нужно право создавать ConfigMap).
          «Add to Grafana» сохраняет дашборд как ConfigMap с меткой{" "}
          <span className="font-mono">grafana_dashboard=1</span> — его
          подхватывает sidecar Grafana (по умолчанию он включён в
          kube-prometheus-stack); «Download Grafana JSON» отдаёт тот же дашборд
          файлом.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Alertmanager — колокольчик с алертами вверху страницы
        </div>
        <div className="mt-1 text-text-muted">
          Единственный из трёх, у которого уже есть готовое место в интерфейсе —
          список текущих алертов в колокольчике в правом верхнем углу.
        </div>
        <Code>
          {`kubectl set env deployment/vinaire -n <namespace> \\
  ALERTMANAGER_URL=http://<адрес-alertmanager>:9093
kubectl rollout restart deployment/vinaire -n <namespace>`}
        </Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Loki — поиск по истории логов в Pod → Logs
        </div>
        <div className="mt-1 text-text-muted">
          Живой хвост логов пода (верхняя часть вкладки Logs) идёт напрямую из
          Kubernetes и Loki для этого не нужен. Loki подключает нижнюю часть той
          же вкладки — поиск по логам за прошлый период. Он рассчитывает, что
          сборщик логов в кластере (Promtail, Grafana Agent и т.п.) подписывает
          строки метками <span className="font-mono">namespace</span> и{" "}
          <span className="font-mono">pod</span> — это самое частое соглашение,
          но не единственное; если у вашего сборщика метки называются иначе,
          поиск просто не найдёт логи конкретного пода.
        </div>
        <Code>
          {`kubectl set env deployment/vinaire -n <namespace> \\
  LOKI_URL=http://<адрес-loki>:3100
kubectl rollout restart deployment/vinaire -n <namespace>`}
        </Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">Prometheus</div>
        <div className="mt-1 text-text-muted">
          Prometheus рисует вкладку Metrics на страницах Pod, Deployment и Node
          — история CPU, памяти, сети и файловой системы со ступенчатым графиком
          (диапазон 1 ч — 7 дней, живое обновление каждые 10 секунд). Текущие
          значения на Overview и в Nodes по-прежнему берутся из metrics-server и
          Prometheus не требуют. Vinaire сам составляет PromQL и ждёт обычные
          метрики cAdvisor из kubelet (
          <span className="font-mono">container_cpu_usage_seconds_total</span>,{" "}
          <span className="font-mono">container_memory_working_set_bytes</span>,{" "}
          <span className="font-mono">container_network_*_bytes_total</span>,{" "}
          <span className="font-mono">container_fs_usage_bytes</span>) — их
          отдаёт kube-prometheus-stack «из коробки». Для Node нужна метка{" "}
          <span className="font-mono">node</span> на этих сериях (в
          kube-prometheus-stack она есть). Если какой-то метрики нет (частый
          случай — файловая система пода на containerd), вкладка честно пишет
          «нет данных», а не рисует пустой график; без PROMETHEUS_URL — «метрики
          недоступны».
        </div>
        <Code>
          {`kubectl set env deployment/vinaire -n <namespace> \\
  PROMETHEUS_URL=http://<адрес-prometheus>:9090
kubectl rollout restart deployment/vinaire -n <namespace>`}
        </Code>
      </div>
    </div>
  );
}
