"use client";

import Link from "next/link";
import { Code } from "./Code";

export const fullClusterRoleYaml = `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: vinaire-viewer
rules:
  - apiGroups: ["", "apps", "batch", "networking.k8s.io"]
    resources:
      [
        "pods", "deployments", "statefulsets", "daemonsets", "jobs",
        "configmaps", "secrets", "services", "ingresses", "events",
        "replicasets", "serviceaccounts", "persistentvolumeclaims",
        "persistentvolumes", "nodes",
      ]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["metrics.k8s.io"]
    resources: ["pods", "nodes"]
    verbs: ["get", "list"]
  - apiGroups: [""]
    resources: ["pods/log"]
    verbs: ["get"]
  - apiGroups: [""]
    resources: ["pods/exec"]
    verbs: ["create"]
  - apiGroups: ["storage.k8s.io"]
    resources: ["storageclasses"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["rbac.authorization.k8s.io"]
    resources: ["roles", "rolebindings", "clusterroles", "clusterrolebindings"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["gateway.networking.k8s.io"]
    resources: ["gateways", "httproutes"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["apiextensions.k8s.io"]
    resources: ["customresourcedefinitions"]
    verbs: ["get", "list", "watch"]
  # Разрешение на запись — ровно 3 действия с Deployment, ничего больше.
  - apiGroups: ["apps"]
    resources: ["deployments"]
    verbs: ["patch", "delete"]`;

export function ClusterHelp() {
  return (
    <div className="flex flex-col gap-5">
      <div>
        <div className="mb-1 text-[13px] font-semibold">
          Как подключить кластер
        </div>
        <div className="text-xs text-text-muted">
          Все способы добавления кластера собраны в одном месте — на странице{" "}
          <Link href="/clusters" className="text-accent-text">
            Clusters
          </Link>{" "}
          (пункт «Clusters» в боковом меню). Нажмите «Add cluster» — или «+ Add
          cluster» в выпадающем списке кластеров в верхней панели — и выберите
          способ. Другого места, где можно добавить кластер, в Vinaire нет.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Какой способ выбрать
        </div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            <span className="font-semibold text-foreground">
              Found on this machine
            </span>{" "}
            — второй кластер стоит на той же машине, где запущена Vinaire
            (домашний сервер, ноутбук: k3s, k3d, kind, minikube). Vinaire сама
            находит его по kubeconfig-файлам, вам остаётся подтвердить.
          </li>
          <li>
            <span className="font-semibold text-foreground">
              Import existing (SSH)
            </span>{" "}
            — кластер k3s уже работает на другом сервере: Vinaire заходит туда
            по SSH, забирает kubeconfig и подключается.
          </li>
          <li>
            <span className="font-semibold text-foreground">
              Create new (SSH)
            </span>{" "}
            — есть чистый сервер, на нём нужен новый кластер: Vinaire сама
            ставит k3s.
          </li>
          <li>
            <span className="font-semibold text-foreground">
              Server URL + token
            </span>{" "}
            — любой кластер, к которому у вас есть адрес API и токен
            ServiceAccount (самое узкое и безопасное: токен можно ограничить
            ровно нужными правами). Пошаговая инструкция ниже.
          </li>
          <li>
            <span className="font-semibold text-foreground">
              Import via kubeconfig
            </span>{" "}
            — любой дистрибутив, включая облачные: вставляете или загружаете
            kubeconfig.
          </li>
        </ul>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Found on this machine — когда это работает
        </div>
        <div className="mt-1 text-text-muted">
          Vinaire должна быть запущена прямо на машине (бинарник или Docker на
          хосте) и ей нужно место, где хранить зашифрованный список кластеров —
          переменная <span className="font-mono">VINAIRE_DATA_DIR</span>. Она
          ищет в <span className="font-mono">$KUBECONFIG</span>,{" "}
          <span className="font-mono">~/.kube/config</span>,{" "}
          <span className="font-mono">/etc/rancher/k3s/k3s.yaml</span> и в путях
          из <span className="font-mono">DISCOVERY_KUBECONFIG_PATHS</span>. k3d
          и kind находятся через их записи в kubeconfig — доступ к Docker-сокету
          Vinaire не нужен и не используется. Кластер, который Vinaire уже
          использует, в списке помечен «already added».
        </div>
        <Code>
          {`# запуск Vinaire прямо на машине
cd backend
VINAIRE_DATA_DIR=$HOME/.vinaire AUTH_MODE=disabled go run .`}
        </Code>
        <div className="mt-1 text-text-muted">
          Файл <span className="font-mono">k3s.yaml</span> по умолчанию читает
          только root, а Vinaire сама никогда не повышает права и не вызывает
          sudo. Если он показан как «not readable» — скопируйте его туда, где
          Vinaire может его прочитать, и нажмите Rescan:
        </div>
        <Code>
          {`sudo cp /etc/rancher/k3s/k3s.yaml ~/.kube/k3s.yaml
sudo chown $USER ~/.kube/k3s.yaml
# и добавьте путь в DISCOVERY_KUBECONFIG_PATHS (или в KUBECONFIG)`}
        </Code>
        <div className="mt-1 text-text-muted">
          <span className="font-semibold text-foreground">
            Если Vinaire запущена внутри кластера (как под)
          </span>{" "}
          — этот способ недоступен: под не видит файлы вашего компьютера, и
          мастер сам об этом скажет. Используйте «Import via kubeconfig»: на
          вашей машине выполните
        </div>
        <Code>
          {`kubectl config get-contexts
kubectl config view --raw --minify --flatten --context <имя-контекста>`}
        </Code>
        <div className="mt-1 text-text-muted">
          и вставьте вывод. Адрес сервера в нём должен быть доступен из пода:
          внутри пода <span className="font-mono">127.0.0.1</span> — это сам
          под, поэтому используйте адрес машины в сети или, для k3d на Docker
          Desktop, <span className="font-mono">host.docker.internal</span>.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Import / Create по SSH — что нужно
        </div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            Доступ по SSH (лучше по ключу) к серверу. Перед входом Vinaire
            покажет отпечаток SSH-ключа сервера — сверьте его командой{" "}
            <span className="font-mono">
              ssh-keygen -lf /etc/ssh/ssh_host_*_key.pub
            </span>{" "}
            на самом сервере и подтвердите. Если ключ по пути изменится,
            подключение прервётся до отправки пароля.
          </li>
          <li>
            Пароль и ключ нужны только на время операции: Vinaire держит их в
            памяти, нигде не сохраняет и не пишет в логи. Работает только по
            HTTPS (для локальной отладки есть{" "}
            <span className="font-mono">PROVISION_ALLOW_INSECURE=true</span>).
          </li>
          <li>
            У вас должно быть право создавать узлы в текущем кластере (RBAC{" "}
            <span className="font-mono">create</span> на{" "}
            <span className="font-mono">nodes</span>).
          </li>
          <li>
            <span className="font-semibold text-foreground">
              Адрес кластера
            </span>{" "}
            — тот адрес, по которому Vinaire (и вы) будете к нему обращаться.
            При создании k3s выпускает сертификат только на этот адрес (
            <span className="font-mono">--tls-san</span>), поэтому подключение
            по другому адресу даст ошибку TLS. Если нужен порт или имя, отличные
            от <span className="font-mono">адрес:6443</span> — заполните «API
            URL».
          </li>
          <li>
            В «Distribution» можно выбрать{" "}
            <span className="font-semibold text-foreground">
              Kubernetes (kubeadm)
            </span>{" "}
            вместо k3s — обычный «настоящий» Kubernetes на Debian/Ubuntu. Для
            Create потребуется сервер минимум с 2 CPU и 2 ГБ RAM, с доступом к{" "}
            <span className="font-mono">pkgs.k8s.io</span> и{" "}
            <span className="font-mono">registry.k8s.io</span>. Vinaire сама
            отключит swap, включит нужные модули ядра и sysctl, поставит
            containerd и закреплённые пакеты kubelet/kubeadm/kubectl, выполнит{" "}
            <span className="font-mono">kubeadm init</span> и поставит сеть
            подов (Flannel или Calico — версии закреплены в конфигурации
            бэкенда, а не «latest»). Опции: версия Kubernetes, CNI, «single
            node» (запускать нагрузку и на control-plane) и{" "}
            <span className="font-semibold text-foreground">
              control-plane endpoint
            </span>{" "}
            — задайте его сразу, если когда-нибудь может понадобиться HA:
            добавить его потом практически невозможно. Список версий и CNI лежит
            в <span className="font-mono">kubeadm.json</span> бэкенда (или в
            файле из <span className="font-mono">KUBEADM_CONFIG</span>).
          </li>
          <li>
            Кластер kubeadm создаётся пустым — в нём нет Ingress-контроллера,
            StorageClass и metrics-server, поэтому графики CPU/памяти будут
            «unavailable», а PersistentVolumeClaim будут висеть в Pending, пока
            вы их не установите (мастер напомнит об этом после создания).
          </li>
          <li>
            Create откажется работать (ничего не меняя), если на сервере уже
            есть <span className="font-mono">/etc/rancher/k3s</span> или занят
            порт 6443 — для готового кластера используйте Import. Установка
            занимает 1–2 минуты; поддерживается один сервер (без HA). После
            создания Vinaire предложит «Add worker nodes» — см. «Добавление
            ноды».
          </li>
        </ul>
      </div>

      <div>
        <div className="font-semibold text-foreground">Типы кластеров</div>
        <div className="mt-1 text-text-muted">
          Каждому кластеру присваивается тип: k3s, k3d, kind, minikube,
          microk8s, kubeadm, managed (облачный) или unknown. Он определяется
          автоматически, показан значком в переключателе кластеров и на странице
          Clusters и может быть исправлен там же в выпадающем списке. Тип влияет
          только на одно: кнопка «Add node» показывается для k3s и kubeadm, где
          добавить сервер по SSH имеет смысл, и скрыта для k3d/kind (там «ноды»
          — это контейнеры), minikube и облачных кластеров.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Что хранится и как защищено
        </div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            Список добавленных кластеров (с их учётными данными) шифруется
            AES-256-GCM. Ключ берётся из{" "}
            <span className="font-mono">CLUSTER_STORE_KEY</span> (base64, 32
            байта: <span className="font-mono">openssl rand -base64 32</span>),
            а если её нет — генерируется и лежит отдельно: в Secret{" "}
            <span className="font-mono">vinaire-clusters-key</span> (в кластере)
            или в файле с правами 0600 в{" "}
            <span className="font-mono">VINAIRE_DATA_DIR</span>.
          </li>
          <li>
            В мастере, если шифрование недоступно, это будет написано прямо
            («stored UNENCRYPTED»).
          </li>
          <li>
            Из kubeconfig берутся учётные данные только выбранного контекста,
            только встроенные в файл (inline); exec-плагины, ссылки на файлы и
            proxy-url не поддерживаются — они запускали бы команды или читали
            файлы на машине Vinaire.
          </li>
          <li>
            Один и тот же кластер нельзя добавить дважды под разными именами.
            «Remove» убирает только запись в Vinaire — сам кластер не
            затрагивается и продолжает работать.
          </li>
        </ul>
      </div>

      <div>
        <div className="font-semibold text-foreground">Частые ошибки</div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            <span className="font-mono">
              x509: certificate is valid for …, not …
            </span>{" "}
            — сертификат кластера не включает адрес, по которому подключается
            Vinaire. Используйте адрес из списка в ошибке, поле «API URL» или
            создайте кластер с нужным{" "}
            <span className="font-mono">--tls-san</span>.
          </li>
          <li>
            «already registered as …» — такой кластер уже добавлен (определяется
            по его реальному идентификатору, а не по адресу).
          </li>
          <li>
            «cluster management is unavailable…» — некуда сохранять список:
            запустите Vinaire в кластере или задайте{" "}
            <span className="font-mono">VINAIRE_DATA_DIR</span>.
          </li>
          <li>
            «exec plugin… not supported» — в kubeconfig учётные данные
            получаются запуском программы (так делают EKS/GKE). Возьмите токен
            ServiceAccount и используйте «Server URL + token».
          </li>
          <li>
            Статус «unreachable» на странице Clusters — Vinaire не достучалась
            до API: проверьте адрес, сеть и что кластер запущен.
          </li>
        </ul>
      </div>

      <div>
        <div className="mb-1 text-[13px] font-semibold">
          Способ «Server URL + token»: пошагово
        </div>
        <div className="text-xs text-text-muted">
          Vinaire не хранит своих собственных прав доступа — она заходит в
          подключаемый кластер под учётной записью (ServiceAccount), которую вы
          создаёте сами, и видит/может делать ровно то, что этой учётной записи
          разрешает RBAC в самом кластере. Ниже — как её создать и подключить.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Если у вас несколько кластеров (например, два локальных k3d)
        </div>
        <div className="mt-1 text-text-muted">
          Все команды <span className="font-mono">kubectl</span> ниже
          выполняются в том кластере, который сейчас выбран у вас в терминале
          (текущий «context»), а не в том, что открыт в самой Vinaire — это два
          независимых понятия. Посмотрите список доступных кластеров и
          переключитесь на нужный, прежде чем выполнять шаги 1–5:
        </div>
        <Code>
          {`kubectl config get-contexts
kubectl config use-context <имя-нужного-кластера>`}
        </Code>
        <div className="mt-1 text-text-muted">
          Если сомневаетесь, какой context куда ведёт — сравните адрес сервера
          ниже (шаг 4) с тем, что открывается в браузере/консоли провайдера.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          1. Namespace для служебной учётной записи
        </div>
        <div className="mt-1 text-text-muted">
          Посмотреть, какие namespace уже есть в кластере:
        </div>
        <Code>{`kubectl get namespaces`}</Code>
        <div className="mt-1 text-text-muted">
          Можно использовать существующий (например,{" "}
          <span className="font-mono">default</span>) или создать отдельный —
          так проще потом найти и удалить всё, что относится к Vinaire, одной
          командой:
        </div>
        <Code>{`kubectl create namespace vinaire-viewer`}</Code>
        <div className="mt-1 text-text-muted">
          Дальше везде подставляйте выбранный namespace вместо{" "}
          <span className="font-mono">&lt;namespace&gt;</span>.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          2. Создайте ServiceAccount в этом namespace
        </div>
        <Code>{`kubectl create serviceaccount vinaire-viewer -n <namespace>`}</Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          3. Выдайте ей права (RBAC)
        </div>
        <div className="mt-1 text-text-muted">
          Два варианта — выберите один.
        </div>

        <div className="mt-3 rounded-md border border-border p-3">
          <div className="text-[12.5px] font-semibold text-foreground">
            Вариант A (рекомендуется): роль под возможности Vinaire
          </div>
          <div className="mt-1 text-text-muted">
            Даёт ровно то, что умеет Vinaire: просмотр Pods/Deployments/
            ConfigMaps/Secrets/сеть/RBAC/метрики/кастомные ресурсы, плюс три
            действия с Deployment (restart/delete/rollback) — без полного
            cluster-admin. Сохраните в файл и примените:
          </div>
          <Code>{fullClusterRoleYaml}</Code>
          <Code>
            {`kubectl apply -f vinaire-viewer-role.yaml
kubectl create clusterrolebinding vinaire-viewer \\
  --clusterrole=vinaire-viewer --serviceaccount=<namespace>:vinaire-viewer`}
          </Code>
          <div className="mt-2 text-text-muted">
            <span className="font-semibold">Изменение самой Vinaire</span> —
            добавить или удалить кластер, сменить его тип, режим и источники
            GitOps — не действие Kubernetes, поэтому нужно отдельное право,
            которого нет у обычных пользователей. Vinaire спрашивает кластер,
            может ли пользователь{" "}
            <span className="font-mono">create/update/delete</span> ресурсы{" "}
            <span className="font-mono">clusters.vinaire.io</span> и{" "}
            <span className="font-mono">gitops.vinaire.io</span> (самих ресурсов
            в кластере нет — это имена права; поэтому роль задаётся YAML-ом, а
            не командой{" "}
            <span className="font-mono">kubectl create clusterrole</span>).
            Выдайте её тем, кто администрирует Vinaire; чарт создаёт такую роль
            (<span className="font-mono">&lt;release&gt;-admin</span>) без
            привязок:
          </div>
          <Code>
            {`apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: vinaire-admin
rules:
  - apiGroups: ["vinaire.io"]
    resources: ["clusters", "gitops"]
    verbs: ["create", "update", "delete"]`}
          </Code>
          <Code>
            {`kubectl create clusterrolebinding vinaire-admin-me \
  --clusterrole=vinaire-admin --serviceaccount=<namespace>:vinaire-viewer`}
          </Code>
        </div>

        <div className="mt-3 rounded-md border border-border p-3">
          <div className="text-[12.5px] font-semibold text-foreground">
            Вариант B: быстро, только для одноразового локального кластера
          </div>
          <div className="mt-1 text-text-muted">
            Привязать встроенную роль{" "}
            <span className="font-mono">cluster-admin</span> — без составления
            своей роли, но полный доступ ко всему кластеру. Не используйте это
            для чего-то важного или для чужого/боевого кластера:
          </div>
          <Code>
            {`kubectl create clusterrolebinding vinaire-viewer \\
  --clusterrole=cluster-admin --serviceaccount=<namespace>:vinaire-viewer`}
          </Code>
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          4. Узнайте адрес API-сервера этого кластера
        </div>
        <Code>{`kubectl cluster-info`}</Code>
        <div className="mt-1 text-text-muted">
          Верхняя строка («Kubernetes control plane is running at ...») — это и
          есть адрес для поля «Server URL» ниже.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          5. Получите токен ограниченного срока действия
        </div>
        <div className="mt-1 text-text-muted">
          Флаг <span className="font-mono">--duration</span> напрямую задаёт
          срок жизни сессии в Vinaire — не выдавайте бессрочные токены ни для
          чего, кроме одноразового локального теста.
        </div>
        <Code>{`kubectl create token vinaire-viewer -n <namespace> --duration=1h`}</Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          6. Заполните форму «Server URL + token» в мастере
        </div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            <span className="font-semibold text-foreground">
              Name in Vinaire
            </span>{" "}
            — произвольное короткое имя, под которым кластер будет показан в
            переключателе кластеров (например,{" "}
            <span className="font-mono">prod-eu</span>).
          </li>
          <li>
            <span className="font-semibold text-foreground">Server URL</span> —
            адрес из шага 4.
          </li>
          <li>
            <span className="font-semibold text-foreground">
              ServiceAccount token
            </span>{" "}
            — токен из шага 5.
          </li>
          <li>
            <span className="font-semibold text-foreground">
              CA certificate
            </span>{" "}
            — необязательно; без него проверка TLS-сертификата для этого
            кластера будет отключена (подходит только для тестовых окружений, не
            для прод-кластера за реальным сертификатом).
          </li>
        </ul>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          7. Что происходит дальше
        </div>
        <div className="mt-1 text-text-muted">
          Vinaire проверяет подключение реальным вызовом к API-серверу перед
          сохранением — если данные неверны, вы увидите ошибку и ничего не
          сохранится. Дальше именно RBAC-роль, которую вы выдали на шаге 3,
          определяет, что можно увидеть и сделать — Vinaire ничего не добавляет
          и не убавляет сверху. Подключённые кластеры видны и переключаются
          через выпадающий список в верхней панели.
        </div>
      </div>
    </div>
  );
}
