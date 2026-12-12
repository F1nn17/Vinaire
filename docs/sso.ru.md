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
