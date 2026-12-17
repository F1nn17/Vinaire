# Установка без доступа в интернет

[English](./air-gapped.md) · **Русский**

Самому Vinaire внешняя сеть для работы не нужна: он говорит с кластерами, которые вы зарегистрировали, и с вашим провайдером входа, если он есть. Наружу ходит несколько **необязательных возможностей**.
Здесь сказано, что зеркалировать и что ожидать выключенным. Страница написана по коду и чарту; прогон в по-настоящему изолированной сети **не проверялся** (у тестового кластера есть интернет).

## Что зеркалировать

| Что | Откуда | Что делать |
|---|---|---|
| Образ | `ghcr.io/f1nn17/vinaire:<версия>` | скопируйте в свой реестр (`crane copy` / `skopeo copy`, по дайджесту), задайте `image.repository`, `image.tag` и `imagePullSecrets`, если реестру нужен вход |
| Чарт | `oci://ghcr.io/f1nn17/charts/vinaire` | один раз `helm pull` на машине с доступом, принесите `.tgz`, `helm install vinaire ./vinaire-<версия>.tgz`; или `helm push` в ваш OCI-реестр |
| Их подписи | cosign (keyless) | проверьте **до** копирования (`scripts/verify-release.sh <версия>`) и сохраните проверенный дайджест; копирование по дайджесту его сохраняет |

## Что необязательно и ходит наружу

- **Маркетплейс** читает репозитории чартов из `catalog.json` / `CATALOG_CONFIG` (только https). Направьте `CATALOG_CONFIG` (через `extraEnv`) на каталог с **вашими внутренними** репозиториями или OCI-реестром; чарты, которые он ставит,
  сами тянут свои образы, их нужно зеркалировать. Без доступного репозитория маркетплейс пуст, остальное не ломается.
- **«Установка из образа»** называет официальные образы издателей (Docker Hub, quay.io); **список тегов** (`/api/v1/images/tags`) читает эти два реестра. Без доступа список тегов недоступен; образы должны лежать в вашем реестре под теми же
  именами, иначе pod их не скачают.
- **Создание кластеров** (kubeadm/k3s по SSH) скачивает пакеты и манифесты из интернета (pkgs.k8s.io, registry.k8s.io, установщик k3s); офлайн не работает.
- **Мастер настройки Keycloak** работает с Keycloak, до которого есть путь, в том числе внутри сети; NetworkPolicy чарта никогда не открывает исходящий доступ на публичный адрес — нужное разрешайте через `egressAllow`.
- **Трассы** уходят на коллектор, который вы назвали (`tracing.endpoint`), он вполне может быть внутри.

## Что ограниченная сеть требует от вас

- Свой CA: добавьте его в доверенные для pod Vinaire, если им подписаны ваш Keycloak, коллектор или реестр (зарегистрированный кластер несёт свой CA в собственной записи).
- DNS для Kubernetes API (`kubernetes.default.svc`) и для вашего провайдера входа.
- Prometheus, которому доступен порт метрик, если вы пользуетесь алертами (`metrics.prometheusRule`).

## Офлайн-рендер чарта

`helm template` без кластера не знает API. При `groupRoles.enabled` чарт решает о `ValidatingAdmissionPolicy` по списку API, поэтому офлайн-рендер в режиме `auto` её пропускает. **`helm template` ни о чём не предупреждает** (NOTES.txt он не выводит); NOTES.txt предупреждает только при `helm install` / `helm upgrade`, а после установки — Settings → Security (`inst-grouproles-no-policy`). Передайте рендеру API или задайте `groupRoles.admissionPolicy=true`, чтобы он падал:

```bash
helm template vinaire charts/vinaire -n vinaire --set groupRoles.enabled=true --set keycloak.serviceAccountSignIn.enabled=true --api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy
```

Другие инструменты, которые рендерят чарт:

- **Kustomize `helmCharts`** — у записи есть список `apiVersions`, он передаётся Helm как `--api-versions` (проверено по исходникам Kustomize, `api/types/helmchartargs.go`):

  ```yaml
  helmCharts:
    - name: vinaire
      releaseName: vinaire
      namespace: vinaire
      apiVersions:
        - admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy
      valuesInline:
        groupRoles: {enabled: true}
        keycloak: {serviceAccountSignIn: {enabled: true}}
  ```

- **Argo CD** — по умолчанию рендерит с API-версиями целевого кластера (в Helm-источнике их можно переопределить через `apiVersions`), поэтому ничего передавать не нужно.
- **Flux `HelmRelease`** — helm-controller запускает Helm против кластера, поэтому берётся собственный список API кластера и флаг не нужен. Не проверено: точное место в helm-controller, где читается список API.

## Не проверено

Полная установка в сети без пути в интернет и что показывает каждая необязательная возможность, когда её узел недоступен (код возвращает для неё ошибку; текст страницы разобран не для каждого случая).
