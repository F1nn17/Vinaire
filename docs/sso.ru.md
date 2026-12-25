# Вход через корпоративный единый вход (SSO)

[In English](./sso.md)

Vinaire говорит на **OpenID Connect (OIDC)**. SAML и LDAP сам он не понимает. Корпоративное SSO подключается одним из двух способов; выбирайте по
тому, что вы контролируете.

| | А. Через Keycloak (мастер Vinaire) | Б. Ваш OIDC-провайдер напрямую (`authMode: oidc`) |
|---|---|---|
| Подходит для | всего, что умеет Keycloak: SAML, LDAP / Active Directory, другой OIDC-провайдер | OIDC-провайдера, который у вас уже есть: Entra ID, Okta, Google, Dex, … |
| API-сервер Kubernetes должен доверять провайдеру | **нет** — Vinaire выдаёт каждому человеку токен ServiceAccount | **да** — кластер получает сам ID-токен |
| Провайдер может быть по обычному http | да, в частной сети (`keycloak.allowHttpPrivateNetwork`) | нет — API-сервер принимает только `https` issuer |
| Группы становятся правами | не силами Vinaire (решение, см. [decisions.md](./decisions.md)); роли привязываются к человеку | да, через `--oidc-groups-claim` самого API-сервера |
| Продление сессии, пока человек не отключён | да (refresh-токен) | только с `oidc.offlineAccess: true` и провайдером, который тогда выдаёт refresh-токен; иначе сессия живёт столько же, сколько ID-токен |
| Кто настраивает | администратор, Настройки → Вход | оператор, значения чарта и флаги API-сервера |

## А. Через Keycloak

Поднимите Keycloak (или поставьте его из Настроек → Вход) и настройте вход из Настроек Vinaire, а в realm Keycloak добавьте корпоративное SSO
в разделе **Identity providers** (SAML v2, OpenID Connect или User federation → LDAP). Люди входят на странице компании, Keycloak ручается за
них перед Vinaire. Дальше всё как при обычном входе через Keycloak: см. раздел README про вход через Keycloak. Настраивать API-сервер не нужно.

## Б. Ваш OIDC-провайдер напрямую

1. **Зарегистрируйте Vinaire клиентом** у провайдера: конфиденциальный клиент, Authorization Code с PKCE, redirect URI
   `https://<хост-vinaire>/api/v1/auth/oidc/callback`. Vinaire запрашивает scope `openid profile email`.
2. **Задайте значения чарта** (секрет можно взять из готового Secret, `oidc.existingSecret`):

   ```yaml
   authMode: oidc
   oidc:
     issuerURL: https://sso.example.com/realms/corp   # должен отдавать /.well-known/openid-configuration
     clientID: vinaire
     clientSecret: "…"                                  # или oidc.existingSecret
     redirectURL: https://vinaire.example.com/api/v1/auth/oidc/callback
     usernameClaim: ""                                  # необязательно, см. ниже
     offlineAccess: false                               # необязательно, см. ниже
   ```

   **Продление сессии.** С `oidc.offlineAccess: true` (`OIDC_OFFLINE_ACCESS`) Vinaire дополнительно запрашивает scope `offline_access`. Dex, Entra ID и
   Okta выдают refresh-токен только для него; с ним сессия живёт до максимального срока, а её ID-токен обновляется в фоне, пока провайдер
   ручается за человека (отключённый человек или отозванная сессия у провайдера завершают сессию Vinaire при следующем продлении; недоступный провайдер
   терпится час). API-сервер по-прежнему должен доверять issuer, а кластер видит срок жизни ID-токена.
   По умолчанию выключено: провайдер, не знающий этот scope, может отказать во входе, а некоторые провайдеры держат такой токен живым и после конца
   сеанса единого входа человека — закончить его может только отключение человека у провайдера.

   **Имя, под которым человека показывают** (меню пользователя, журнал аудита — но не идентичность, она задаётся парой issuer + subject; журнал аудита записывает её рядом с именем как `subject`, так что двое с одинаковым именем различимы) —
   это claim, названный в `oidc.usernameClaim` (`OIDC_USERNAME_CLAIM`), иначе `preferred_username` (Keycloak), иначе `name` (Dex), иначе `email`.
   Задайте его, если ни одно из этих не то имя, которое вам нужно, например `upn` или claim с пространством имён вроде `https://example.com/name`.
   Значение очищается (без управляющих символов, не длиннее 128 символов), а то, что не похоже на имя claim, останавливает под при запуске.

   **Свой удостоверяющий центр.** Если сертификат издателя подписан вашим CA, доверять ему должен и Vinaire — `--oidc-ca-file`
   ниже настраивает только API-сервер. Положите CA в ConfigMap в пространстве имён Vinaire (`kubectl -n vinaire create configmap idp-ca
   --from-file=ca.pem`) и добавьте в values:

   ```yaml
   extraVolumes:
     - {name: idp-ca, configMap: {name: idp-ca}}
   extraVolumeMounts:
     - {name: idp-ca, mountPath: /etc/vinaire/idp-ca, readOnly: true}
   extraEnv:
     - {name: SSL_CERT_FILE, value: /etc/vinaire/idp-ca/ca.pem}
   ```

3. **Сделайте так, чтобы API-сервер Kubernetes доверял тому же issuer.** Vinaire отправляет в кластер ID-токен человека как его bearer-токен,
   значит кластер должен его принять. В кластере, которым вы управляете (kubeadm, k3s), это флаги API-сервера:

   ```text
   --oidc-issuer-url=https://sso.example.com/realms/corp
   --oidc-client-id=vinaire
   --oidc-username-claim=email        # или другой уникальный и стабильный claim
   --oidc-username-prefix=oidc:
   --oidc-groups-claim=groups         # если провайдер кладёт группы в ID-токен
   --oidc-groups-prefix=oidc:
   ```

   (k3s: `kube-apiserver-arg` в `/etc/rancher/k3s/config.yaml`.) Issuer должен быть `https` с сертификатом, которому доверяет API-сервер
   (для частного CA — `--oidc-ca-file`). В управляемом кластере (EKS, GKE, AKS) OIDC-провайдер регистрируется своим способом; следуйте
   документации провайдера облака. `client-id` должен совпадать с audience ID-токена — это client ID Vinaire.
4. **Привяжите права** к людям или группам, как для любого OIDC-пользователя Kubernetes, например
   `kubectl create clusterrolebinding … --user='oidc:alice@example.com'` или `--group='oidc:platform-admins'`. Без привязки человек входит, а каждый
   вызов кластера отвечает `403`. Если API-сервер **не** доверяет issuer, вызовы отвечают `401`, и интерфейс выходит из сессии.

### Если API-сервер перенастроить нельзя

Прямой режим требует флагов на API-сервере и `https` issuer (шаг 3). Где это невозможно — управляемый или чужой кластер, issuer по обычному http —
поставьте между ними Keycloak (раздел А): он принимает корпоративное SSO как внешнего провайдера (OIDC, SAML, LDAP), а Vinaire выдаёт каждому человеку
токен ServiceAccount, так что кластеру доверять нечему. Цена: группы Keycloak не становятся правами, роли привязываются к человеку.

## Выход у провайдера завершает сессию Vinaire (back-channel logout)

В мастере Keycloak (Настройки → Вход) отметьте **Завершать сессии Vinaire, когда человек выходит из Keycloak** (в интерфейсе — «End Vinaire sessions when the person signs out of Keycloak»). Мастер запишет
`https://<vinaire>/api/v1/auth/oidc/backchannel-logout` как *Backchannel logout URL* клиента с *session required*. После этого, когда человек выходит из Keycloak, его отключают или завершают его сессию в консоли
администратора, Keycloak вызывает этот адрес, и Vinaire за секунды завершает сессии человека на всех репликах; без этого — при ближайшем продлении (по умолчанию через 30 минут).

- Keycloak должен достучаться до **публичного** адреса Vinaire (через ваш ingress); адрес, работающий только внутри кластера, не виден Keycloak снаружи него.
- **Пусть до этого пути достаёт только Keycloak.** Сессия ему не нужна, поэтому любой, кто до него дотянется, может слать ему мусор: у каждого адреса-источника свой лимит (поток с одного адреса не съедает долю адреса, с которого звонит Keycloak; за ingress источник — это клиент, только если ingress назван в `trustedProxies`), а у всего процесса потолок выше. Но главная защита — на ingress: разрешите `/api/v1/auth/oidc/backchannel-logout` только с адреса Keycloak (для ingress-nginx — второй Ingress на этот один путь с `nginx.ingress.kubernetes.io/whitelist-source-range: <адрес Keycloak>/32`). С настоящим ingress-контроллером здесь не проверялось.
- Если хранилище сеансов недоступно в момент вызова, Vinaire отвечает 503, и повтор Keycloak с тем же токеном принимается (токен считается использованным, только когда сеансы действительно завершены).
- Другие провайдеры: укажите тот же URL как back-channel logout URI клиента и передавайте `sid` в logout-токене. Проверено только по документированному поведению Keycloak.
- Сессии, созданные до этой возможности, не хранят идентификатор сессии провайдера: токен с `sid` и `sub` завершает их по `sub`, токен только с `sid` оставляет их до ближайшего продления.

## Группы и права

Что человеку можно, всегда решает Kubernetes RBAC. Как группа провайдера до него доходит — зависит от способа входа; механизма два, годится любой.

**1. API-сервер доверяет провайдеру (раздел B, `authMode: oidc`).** Так же работает и Headlamp: ID-токен уходит в API-сервер, и группы читает он сам
(`--oidc-groups-claim=groups`, а `--oidc-groups-prefix=oidc:` не даёт им пересечься со встроенными группами). Права группе даёт обычный binding,
и у всех в группе они появляются при следующем входе:

```bash
kubectl create clusterrolebinding platform-admins-view --clusterrole=view --group='oidc:platform-admins'
# или одна из ролей чарта, например «только чтение»:
kubectl create clusterrolebinding platform-readers --clusterrole=<fullname>-reader --group='oidc:platform-readers'
```

Dex и Okta кладут группы в токен только если запрошен scope `groups`: задайте `oidc.extraScopes: [groups]` (`OIDC_EXTRA_SCOPES`; Keycloak он не нужен).
Провайдеру с частным удостоверяющим центром этот центр нужно примонтировать и для Vinaire (`extraVolumes`, `extraVolumeMounts` и `extraEnv: SSL_CERT_FILE`, см. `values.yaml`).
Vinaire здесь ничего не делает, кроме передачи токена. `scripts/e2e-oidc-groups.sh` (задача CI `oidc-groups`) проверяет именно это на k3d-кластере,
API-сервер которого доверяет Dex по https.

**2. Через Keycloak, ServiceAccount на человека (раздел A) — Vinaire сопоставляет группы ролям** (решение владельца от 2026-12-16, оно заменяет решение
от 2026-10-24 «никогда»; [decisions.md](./decisions.md)). В токене ServiceAccount групп нет, поэтому здесь сам Vinaire приводит RoleBinding'и человека
в соответствие с его группами. По умолчанию выключено:

1. Установите с `groupRoles.enabled=true` (нужны `keycloak.serviceAccountSignIn` и зашифрованное хранилище настроек). Это даёт собственной учётке
   Vinaire одно новое право: создавать и удалять RoleBinding и ClusterRoleBinding — и **привязывать только `<fullname>-reader` и `<fullname>-viewer`**
   (глагол `bind` ограничен по имени, всё остальное Kubernetes откажет). Role Vinaire не создаёт и не меняет никогда.
2. Пусть Keycloak кладёт группы в ID-токен: отметьте в настройке Keycloak «Put the person's Keycloak groups into the ID token» (добавится маппер
   *group membership* к клиенту Vinaire, claim `groups`, без ведущего `/`) или добавьте такой маппер сами. Другой claim — `groupRoles.claim` /
   `OIDC_GROUPS_CLAIM`.
3. Settings → Sign-in → **Groups and roles**: добавьте правила «группа → `reader` или `viewer`, на весь кластер или в этих namespace» и сохраните
   (`PUT /api/v1/auth/group-roles`, право `update` на `auth.vinaire.io`; правила зашифрованы в хранилище настроек, в аудите — `group-roles-update`).

Что происходит: при каждом входе и при каждом продлении со свежим ID-токеном Vinaire читает группы человека из только что проверенного токена и приводит
привязки **его аккаунта** в соответствие с правилами: создаёт недостающие и удаляет ставшие ненужными (вышел из группы, правило убрано). Свои привязки
несут `app.kubernetes.io/managed-by: vinaire` и `vinaire.io/group-role-for`; всё остальное — ваш binding из `kubectl`, похожий по имени — не
трогается никогда. Каждое изменение пишется в аудит как `group-roles-applied` (что добавлено/удалено, токенов нет).

Что нужно знать:

- **Как быстро действует изменение.** Правка правил доходит до всех реплик за несколько секунд и применяется к человеку при его следующем входе или
  продлении. Убранный из группы у провайдера теряет роль при ближайшем продлении — не позже срока жизни одного токена (по умолчанию 30 минут).
  Отключённый у провайдера теряет сессию при том же продлении.
- **Сбой закрывает, а не открывает.** Если привязки не удалось прочитать или записать, вход (или продление) отклоняется ошибкой, а не завершается
  с, возможно, устаревшими правами.
- **`viewer` — не «только чтение»** (читает Secret'ы, открывает shell); `reader` — только чтение. Всё шире (`installer`, `admin`, `cluster-admin`) из группы
  не выдаётся никогда: выдавайте по человеку на странице Access control или через `kubectl`.
- **Кто теперь может выдать права.** Тот, кто управляет составом групп у провайдера, может дать человеку `reader` или `viewer` в namespace, названных в
  правилах, — и только их. Это цена механизма: ограничьте круг тех, кто администрирует группы у провайдера, и предпочитайте правила по namespace правилам на весь кластер.
- **Что ограничивает право Vinaire удалять.** RBAC Kubernetes не умеет ограничить `delete` объектами с меткой или префиксом имени, поэтому идентичность Vinaire
  по RBAC может удалить *любую* привязку (создание ограничено проверкой повышения прав). На Kubernetes 1.30+ чарт поэтому ставит ещё и
  `ValidatingAdmissionPolicy` (`groupRoles.admissionPolicy: auto`): этот один ServiceAccount может создавать и удалять только привязки с именем `vinaire-gr-*`
  и метками `app.kubernetes.io/managed-by=vinaire` и `vinaire.io/group-role-for`. На более старом кластере или при `admissionPolicy: false` защита — только код
  Vinaire, и Настройки → Безопасность предупреждает (`inst-grouproles-no-policy`): задайте то же правило через Kyverno или Gatekeeper либо примите, что
  скомпрометированный Vinaire может удалить любую привязку в этом кластере. `admissionPolicy: true` останавливает установку там, где API нет. **Рендер без кластера** (`helm template`, Kustomize `helmCharts`, GitOps-конвейер)
  не знает API, и `auto` молча пропустил бы политику, а `helm template` ничего не предупредит (NOTES.txt показывают только `helm install`/`upgrade`): передайте API рендеру или задайте `true`, тогда рендер без него упадёт. По инструментам (Kustomize `apiVersions`, Argo CD, Flux): [air-gapped.ru.md](air-gapped.ru.md#офлайн-рендер-чарта).
  `helm template vinaire charts/vinaire -n vinaire --set groupRoles.enabled=true --set keycloak.serviceAccountSignIn.enabled=true --api-versions admissionregistration.k8s.io/v1/ValidatingAdmissionPolicy`
- Выключение `groupRoles.enabled` останавливает новые изменения, но уже созданные привязки не удаляет (их список:
  `kubectl get clusterrolebindings,rolebindings -A -l vinaire.io/group-role-for`).
- В режиме идентичности `apiserver` группы не сопоставляются — там действует механизм 1.

Без механизма 2 остаются прежние способы: роль аккаунту человека `oidc-<имя>` (Access control) или один binding на группу
`system:serviceaccounts:<namespace-пользователей>` для роли, допустимой каждому.

Проверено: сверка привязок в брокере (создание, идемпотентный повторный вход, выход из группы, удаление правила, чужие и похожие привязки, сбой,
отклоняющий вход, текст провайдера не попадает в имена и метки — с двумя fuzz-целями), чтение claim, API правил и проверки права, шаг маппера в Keycloak и то,
что вход и продление передают группы брокеру (unit-тесты). Сквозные проверки на настоящем кластере (запуск 2026-12-16 на k3d и в CI задачами `oidc-groups` для механизма 1 и
`keycloak-groups` для механизма 2): механизм 1 — API-сервер с флагами `--oidc-*` против Dex по https с частным CA: без binding 403, binding на `oidc:authors`
даёт роль `view` через Vinaire (Secret'ы всё равно недоступны), binding на группу без префикса не даёт ничего, удаление binding снимает право сразу; механизм 2 —
Keycloak 26: группы и маппер, созданный настройкой, два правила, привязки человека созданы при входе, одна снята после выхода из группы, остальные — вместе с
правилом, привязка, сделанная вручную, не тронута, а попытка собственной учётки Vinaire привязать `cluster-admin` отклонена Kubernetes. Первый прогон механизма 1
выявил, что Vinaire не запрашивал у Dex scope `groups` (отсюда `oidc.extraScopes`). Не проверено здесь: Keycloak старше 24 или не тот, что в CI; группы Okta/Entra (они могут присылать идентификаторы, а не
имена — тогда пишите в правиле идентификатор).

## Что проверено, а что нет

Проверено 2026-12-11 на **Dex v2.41.1** (один статический пользователь) со сборкой Vinaire из `main`, `AUTH_MODE=oidc`, issuer по обычному
`http://localhost` (так работает только прямой режим на машине разработчика; для настоящего окружения используйте https):

- Вход работает от начала до конца: discovery, страница входа Dex, обмен кода, проверка ID-токена, выдача cookie сессии.
- Вызов кластера сразу после этого ответил `401 Unauthorized` — так и должно быть, пока API-серверу не сказали про issuer.
- С Dex `GET /api/v1/auth/me` вернул **пустое имя пользователя**: тогда Vinaire читал только `preferred_username`, а Dex его не присылает. Это
  исправлено (запасные claim выше и `oidc.usernameClaim`); модульный тест входит через провайдера, который присылает только `name`, только `email` или
  свой claim. Сам Dex после исправления заново не гонялся.

Не проверено: что API-сервер на самом деле принимает issuer (положительный путь шага 3), Entra ID, Okta, SAML и LDAP через Keycloak, refresh-токены в
прямом режиме. Продление в фоне на настоящем провайдере (оно покрыто тестом с подписывающей заглушкой), Google (refresh-токен там запрашивается иначе,
`access_type=offline`, а Vinaire его не отправляет). С включённым `oidc.offlineAccess` Dex принял scope, вход прошёл.
