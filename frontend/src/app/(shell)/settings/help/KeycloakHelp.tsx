"use client";

import Link from "next/link";
import { Code } from "./Code";

export function KeycloakHelp() {
  return (
    <div className="flex flex-col gap-5">
      <div>
        <div className="mb-1 text-[13px] font-semibold">
          Вход по логину и паролю (Keycloak / OIDC)
        </div>
        <div className="text-xs text-text-muted">
          По умолчанию Vinaire работает в режиме{" "}
          <span className="font-mono">AUTH_MODE=token</span> — на экране входа
          вставляется готовый Kubernetes-токен (см. раздел «Подключение
          кластера»). Чтобы вместо этого был обычный вход по логину и паролю,
          подключите Keycloak: это делается прямо из Vinaire, на вкладке{" "}
          <span className="font-mono">Sign-in</span> в Settings, без правки
          Deployment и без перезапуска. Весь вход идёт через бэкенд Vinaire, в
          браузере нет ни кода обмена, ни секрета клиента.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">Способы входа</div>
        <div className="mt-1.5 overflow-hidden rounded-md border border-border">
          {[
            [
              "token",
              "по умолчанию",
              "Вставляете токен ServiceAccount. Просто и работает везде; токен нужно получить командой kubectl create token (см. «Права и роли»).",
            ],
            [
              "oidc",
              "для боевого использования",
              "Логин и пароль через Keycloak (его можно поставить и настроить со вкладки Sign-in) или другой OIDC-провайдер — Dex, а через него Google, GitHub и др. API-сервер кластера должен доверять тому же провайдеру (см. ниже).",
            ],
            [
              "disabled",
              "только для локальной разработки",
              "Входа нет, все запросы идут с правами самого Vinaire. Это не «права по умолчанию», а полный доступ для любого, кто откроет адрес — на общих кластерах не включать. На вкладке Sign-in в этом режиме настройки нет.",
            ],
          ].map(([mode, when, what], i) => (
            <div
              key={mode}
              className={`grid grid-cols-[7rem_1fr] gap-3 px-3 py-2.5 ${
                i > 0 ? "border-t border-border" : ""
              }`}
            >
              <div>
                <div className="font-mono text-foreground">{mode}</div>
                <div className="text-[11px] text-text-faint">{when}</div>
              </div>
              <div className="text-text-muted">{what}</div>
            </div>
          ))}
        </div>
      </div>

      <div className="rounded-md border border-warn/60 bg-surface-2 p-3 text-text-muted">
        <span className="font-semibold text-foreground">Важно понимать: </span>
        вход через Keycloak — это про то,{" "}
        <span className="italic">как вы попадаете в Vinaire</span>. А то, как
        Vinaire потом обращается к самому Kubernetes, зависит от режима{" "}
        <span className="font-mono">identityMode</span>, который выбирает
        мастер:
        <ul className="mt-1.5 list-disc pl-5">
          <li>
            <span className="font-mono">serviceaccount</span> — для Keycloak по
            http (и по желанию по https). Vinaire сам проверяет вход, заводит
            каждому человеку собственный ServiceAccount (в namespace{" "}
            <span className="font-mono">&lt;релиз&gt;-vinaire-users</span>) и
            выдаёт к нему короткий токен. API-серверу не нужно доверять
            Keycloak. Новый аккаунт не имеет никаких прав: права выдаёте вы —
            первому администратору командой kubectl (мастер её показывает),
            остальным со страницы Access control. Сессия продлевается, пока
            Keycloak подтверждает человека.
          </li>
          <li className="mt-1">
            <span className="font-mono">apiserver</span> — по умолчанию для
            Keycloak по https. В Kubernetes уходит тот же OIDC id_token, поэтому
            API-сервер кластера должен сам доверять этому Keycloak (флаги вида{" "}
            <span className="font-mono">--oidc-issuer-url</span> у
            kube-apiserver, или аналог у managed-провайдера; мастер показывает
            готовые). Без этого вход пройдёт, а обращения к кластеру будут
            падать с 401. Настраивает это администратор кластера, а не Vinaire.
          </li>
        </ul>
        Если это не ваш случай, оставайтесь на токене.
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Самый простой путь: всё со вкладки Sign-in
        </div>
        <ol className="mt-1 list-decimal pl-5 text-text-muted">
          <li>
            <span className="font-semibold text-foreground">
              Нет своего Keycloak
            </span>{" "}
            — карточка «У меня ещё нет Keycloak». Укажите namespace (по
            умолчанию <span className="font-mono">keycloak</span>), адрес, по
            которому Keycloak будет доступен, класс Ingress и https (сертификат
            контроллера или свой Secret с сертификатом). Версию выберите из
            списка — первой стоит последняя. Vinaire создаст PostgreSQL и
            Keycloak (официальные образы, по одному экземпляру) и Ingress,
            дождётся запуска и сам заполнит форму ниже: адрес и сгенерированного
            администратора. Пароли лежат только в Secret-ах{" "}
            <span className="font-mono">keycloak-db</span> и{" "}
            <span className="font-mono">keycloak</span> (ключ{" "}
            <span className="font-mono">admin-password</span>) — прочитать их
            можно на странице «Secrets» (чтение попадает в аудит).
          </li>
          <li className="mt-1.5">
            <span className="font-semibold text-foreground">
              Свой Keycloak уже есть
            </span>{" "}
            — введите его адрес и учётную запись его администратора. Каждое поле
            в форме подписано: откуда взять значение и что будет по умолчанию
            (realm <span className="font-mono">vinaire</span>, клиент{" "}
            <span className="font-mono">vinaire</span>; они создаются, если их
            ещё нет).
          </li>
          <li className="mt-1.5">
            Нажмите «Set up Keycloak sign-in»: Vinaire создаст realm, клиента
            для себя (confidential, только code flow с PKCE) и, по желанию,
            первого пользователя, проверит их и включит вход на лету. Пароль
            администратора используется один раз и нигде не сохраняется;
            сохраняется только секрет клиента, в зашифрованном виде.
          </li>
          <li className="mt-1.5">
            Вход по токену остаётся запасным, пока вы не выключите его там же
            (выключить можно только после включения Keycloak — запереть себя
            нельзя). Нужно право на{" "}
            <span className="font-mono">auth.vinaire.io</span> (роль{" "}
            <span className="font-mono">-admin</span>).
          </li>
        </ol>
        <div className="mt-1.5 text-xs text-text-faint">
          По умолчанию Vinaire общается с Keycloak только по https: у
          установленного здесь Keycloak должен быть адрес с https (вариант «без
          https» установит Keycloak, но войти через него не даст). Выдать
          сертификат (например, cert-manager) и сделать так, чтобы этот адрес
          открывался из пода Vinaire — задача администратора кластера. Для
          домашнего сервера без сертификата оператор может разрешить http,
          только в частной сети: значение чарта{" "}
          <span className="font-mono">keycloak.allowHttpPrivateNetwork</span>{" "}
          (см. README, раздел про домашний сервер без HTTPS).
        </div>
        <div className="mt-1.5 text-xs text-text-faint">
          Страница входа Keycloak может выглядеть как Vinaire: в мастере галочка
          «Показывать страницу входа Keycloak в оформлении Vinaire». Тема должна
          быть в самом Keycloak: у поставленного сейчас Vinaire она уже есть; в
          Keycloak из кластера, поставленный раньше, её добавляет кнопка
          «Добавить тему в этот Keycloak» (один перезапуск); для Keycloak вне
          кластера скачайте тему там же (zip или ConfigMap). После этого
          запустите настройку ещё раз — она переключит realm на тему. Пока темы
          нет, на странице входа видно только название «Vinaire», а всё
          остальное — родное оформление Keycloak.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Поставить Keycloak другим способом
        </div>
        <div className="mt-1 text-text-muted">
          Keycloak можно поставить и из{" "}
          <Link
            href="/marketplace/install?repo=keycloak&chart=keycloakx"
            className="text-accent-text"
          >
            Marketplace → keycloak/keycloakx
          </Link>{" "}
          (мастер установки подскажет про базу данных и публикацию) или из
          мастера «Install from an image» (пресет Keycloak, нужен уже
          существующий PostgreSQL). После этого заполните форму на вкладке
          Sign-in его адресом и администратором — realm и клиента заводить
          вручную не нужно.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Для оператора: настройка через переменные окружения
        </div>
        <div className="mt-1 text-text-muted">
          Если Vinaire развёртывается по описанию (GitOps, Helm values), вход
          можно задать заранее — тогда вкладка Sign-in не используется (режим{" "}
          <span className="font-mono">AUTH_MODE=oidc</span> принадлежит
          оператору). Realm и confidential-клиент в этом случае создаются в
          Keycloak самостоятельно; Valid redirect URI клиента — ровно адрес
          бэкенда Vinaire.
        </div>
        <Code>
          {`kubectl set env deployment/vinaire -n <namespace> \\
  AUTH_MODE=oidc \\
  OIDC_ISSUER_URL=https://<адрес-keycloak>/realms/<realm> \\
  OIDC_CLIENT_ID=<client id> \\
  OIDC_CLIENT_SECRET=<client secret> \\
  OIDC_REDIRECT_URL=https://<адрес-vinaire>/api/v1/auth/oidc/callback

kubectl rollout restart deployment/vinaire -n <namespace>`}
        </Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Для проверки на своём компьютере
        </div>
        <div className="mt-1 text-text-muted">
          В <span className="font-mono">/keycloak</span> репозитория лежит
          одноразовый Keycloak с готовым realm (данные не сохраняются), с
          пользователями <span className="font-mono">alice/alice</span> и{" "}
          <span className="font-mono">bob/bob</span>:
        </div>
        <Code>{`cd keycloak
docker compose up -d`}</Code>
      </div>
    </div>
  );
}
