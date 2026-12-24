# Руководство администратора

Одна страница: что делать по порядку и где подробности. English version: [admin-guide.md](./admin-guide.md).

## 1. Установка

```bash
helm upgrade --install vinaire oci://ghcr.io/f1nn17/charts/vinaire \
  --namespace vinaire --create-namespace \
  --set ingress.enabled=true --set ingress.className=traefik \
  --set 'ingress.hosts[0].host=vinaire.example.com'
kubectl rollout status deployment/vinaire -n vinaire
```

Открывайте по HTTPS и укажите прокси, который завершает TLS, в `trustedProxies`, иначе учётные данные не принимаются.
Сценарии (локальная проба, реестр, production) и то, что нужно знать при любой установке:
[README](../README.ru.md#установка-helm). Без доступа в интернет: [air-gapped.ru.md](./air-gapped.ru.md). Как проверить образ
и чарт перед установкой: [README](../README.ru.md#проверьте-что-ставите).

HTTPS на этом Ingress — ваш сертификат в `tls.crt` и `tls.key`:

```bash
kubectl create secret tls vinaire-tls -n vinaire --cert=tls.crt --key=tls.key
# адрес, с которого ваш прокси подключается к Vinaire; с Traefik из k3s:
PROXY=$(kubectl get pod -n kube-system -l app.kubernetes.io/name=traefik -o jsonpath='{.items[0].status.podIP}')
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values \
  --set 'ingress.tls[0].secretName=vinaire-tls' --set 'ingress.tls[0].hosts[0]=vinaire.example.com' \
  --set "trustedProxies[0]=$PROXY/32"
kubectl rollout status deployment/vinaire -n vinaire
```

Адрес пода меняется при замене прокси: для постоянной установки укажите небольшую подсеть, где нет никого другого
([README](../README.ru.md#за-обратным-прокси-который-заканчивает-tls-trustedproxies)).

## 2. Вход

| Что у вас есть | Что выбрать | Где описано |
|---|---|---|
| Пока ничего | вставить токен ServiceAccount (по умолчанию) | [README](../README.ru.md#что-нужно-знать-при-любой-установке) |
| Keycloak или его нет, но хочется | Настройки → Вход: мастер | [sso.ru.md](./sso.ru.md) |
| Свой OIDC-провайдер | `authMode: oidc` (API-сервер тоже должен ему доверять) | [sso.ru.md](./sso.ru.md) |

## 3. Права

Vinaire действует от имени вошедшего человека, решает RBAC кластера. Чарт создаёт эти ClusterRole и никому из людей их не
назначает (имена — для релиза `vinaire`):

| Роль | Для чего |
|---|---|
| `vinaire-reader` | только смотреть: без Secret, терминала и изменений |
| `vinaire-viewer` | повседневная работа; **не только чтение** (Secret, терминал, перезапуск, удаление) |
| `vinaire-installer`, `vinaire-node-admin`, `vinaire-rbac-admin`, `vinaire-lifecycle-admin` | по одному виду действий, **в дополнение** к viewer |
| `vinaire-admin` | настройки самого Vinaire и журнал аудита; не администратор кластера, **в дополнение** к viewer |

```bash
kubectl create serviceaccount me -n vinaire
kubectl create clusterrolebinding me-vinaire-viewer --clusterrole=vinaire-viewer --serviceaccount=vinaire:me
kubectl create clusterrolebinding me-vinaire-admin --clusterrole=vinaire-admin --serviceaccount=vinaire:me
kubectl create token me -n vinaire --duration=1h
```

Группы провайдера: [sso.ru.md](./sso.ru.md#группы-и-права). Что открывает каждое право:
[security.ru.md](./security.ru.md#выдача-прав-администраторам).

## 4. Высокая доступность

Задайте `replicaCount: 2` или больше: сеансы тогда лежат запечатанными в общем Secret (около 200) или, если людей больше, в
вашем Redis (`sessions.store: redis`). Задайте `sessions.staleLimit`, если отзыв должен действовать, пока API Kubernetes
недоступен. Большинство лимитов считаются на реплику, и у каждой реплики свой файл аудита: собирайте логи подов.
[README](../README.ru.md#больше-одной-реплики), [session-store.ru.md](./session-store.ru.md) (таблица лимитов),
[observability.ru.md](./observability.ru.md) (метрики, алерты, SIEM), [performance.ru.md](./performance.ru.md).

```bash
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values --set replicaCount=2
```

## 5. Резервные копии

- **Состояние самого Vinaire** (реестр кластеров, настройки входа, источники GitOps и ключ, которым они запечатаны):
  копируйте и данные, *и* ключ, и проверьте восстановление: [key-backup.ru.md](./key-backup.ru.md).
- **Журнал аудита**: `audit.persistence.enabled=true` (одна реплика) или отправляйте логи:
  [security.ru.md](./security.ru.md#как-сохранить-журнал-аудита).

  ```bash
  helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values \
    --set replicaCount=1 --set audit.persistence.enabled=true
  ```

  С Helm 4 включение на работающем релизе падает (`spec.strategy.rollingUpdate: Forbidden`): выполните ту же
  команду с `--server-side=false`.

- **Приложения, установленные из образа** (PostgreSQL, MySQL, MariaDB, Redis, Valkey): дампы и снимки со страницы
  приложения, с ролью `vinaire-lifecycle-admin`. Хранилища S3 задаёте вы в `backup.targets`. Дампы не шифруются.

## 6. Обновление

```bash
helm upgrade vinaire oci://ghcr.io/f1nn17/charts/vinaire --namespace vinaire --reset-then-reuse-values
```

Сначала прочитайте [журнал изменений](../CHANGELOG.md) и заметки об обновлении в [README](../README.ru.md#обновление),
затем откройте Настройки → Безопасность: группа «Эта установка» говорит, где настройка слабая. Какие версии получают
исправления: [support-policy.ru.md](./support-policy.ru.md).

## Если что-то не так

[runbook.ru.md](./runbook.ru.md). Модель безопасности и остаточные риски: [security.ru.md](./security.ru.md),
[threat-model.md](./threat-model.md).
