"use client";

import Link from "next/link";
import { Code } from "./Code";

export function NodeHelp() {
  return (
    <div className="flex flex-col gap-5">
      <div>
        <div className="mb-1 text-[13px] font-semibold">
          Как добавить ноду (рабочий сервер) в кластер
        </div>
        <div className="text-xs text-text-muted">
          На странице{" "}
          <Link href="/nodes" className="text-accent-text">
            Nodes
          </Link>{" "}
          кнопка «Add node»: вы указываете чистый сервер, Vinaire сама заходит
          на него по SSH, ставит k3s-агент и присоединяет сервер к выбранному
          сейчас кластеру. На самом сервере вручную выполнять ничего не нужно.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Когда кнопки «Add node» нет
        </div>
        <div className="mt-1 text-text-muted">
          Кнопка показывается только для кластеров, где добавить машину по SSH
          имеет смысл — типы k3s и kubeadm. Для k3d и kind «ноды» — это Docker-
          контейнеры, minikube — одна виртуальная машина, а облачные кластеры
          масштабируются средствами провайдера, поэтому вместо кнопки вы увидите
          пояснение. Если тип определён неверно — исправьте его на странице{" "}
          <Link href="/clusters" className="text-accent-text">
            Clusters
          </Link>
          .
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">Что нужно заранее</div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            Чистый Linux-сервер с systemd (или OpenRC) и curl/wget, на котором
            ещё нет k3s (иначе проверка остановится и ничего не изменит).
          </li>
          <li>
            Доступ по SSH: root или пользователь с sudo. По ключу — лучше; с
            паролем тоже работает (тот же пароль используется для sudo).
          </li>
          <li>
            Сервер должен видеть API кластера (порт 6443) по адресу, который вы
            укажете, — это проверяется первым же шагом. Адрес должен быть таким,
            каким он виден <span className="italic">с нового сервера</span>, а
            не <span className="font-mono">127.0.0.1</span>.
          </li>
          <li>
            Токен присоединения k3s: либо вставьте его, либо дайте Vinaire SSH
            на control-plane, и она прочитает его сама.
          </li>
          <li>
            У вас должно быть право создавать узлы в кластере (RBAC{" "}
            <span className="font-mono">create</span> на{" "}
            <span className="font-mono">nodes</span>), а Vinaire открыта по
            HTTPS.
          </li>
        </ul>
        <div className="mt-1 text-text-muted">
          Токен на control-plane (k3s) выглядит так:
        </div>
        <Code>{`sudo cat /var/lib/rancher/k3s/server/node-token`}</Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">Шаги в диалоге</div>
        <ol className="mt-1 list-decimal pl-5 text-text-muted">
          <li>
            Введите адрес, порт и пользователя нового сервера и выберите способ
            входа (SSH-ключ рекомендуется).
          </li>
          <li>
            «Joining the cluster»: вставьте токен — или выберите чтение токена с
            control-plane по SSH (тогда нужен и вход на control-plane). Укажите
            адрес API кластера как он виден с нового сервера. Имя ноды и версию
            k3s указывать необязательно: имя по умолчанию — hostname, версия
            подбирается под ваш control-plane, чтобы воркер не оказался новее
            сервера.
          </li>
          <li>
            «Continue»: Vinaire покажет отпечаток SSH-ключа сервера. Сверьте его
            с тем, что выдаёт на самом сервере{" "}
            <span className="font-mono">
              ssh-keygen -lf /etc/ssh/ssh_host_*_key.pub
            </span>
            , и поставьте галочку. Пока не подтверждено — ничего секретного не
            отправляется.
          </li>
          <li>
            «Add node»: идёт установка, лог виден вживую. Обычно 1–2 минуты. В
            конце нода появляется в списке Nodes со статусом Ready.
          </li>
        </ol>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Если кластер — kubeadm (обычный Kubernetes)
        </div>
        <div className="mt-1 text-text-muted">
          Vinaire сама выберет kubeadm по типу кластера. Вместо токена k3s нужна{" "}
          <span className="font-semibold">join-команда</span> — её печатает
          control-plane:
        </div>
        <Code>{`sudo kubeadm token create --print-join-command`}</Code>
        <div className="mt-1 text-text-muted">
          Вставьте её целиком (или дайте Vinaire SSH на control-plane — она
          создаст команду сама). Адрес API берётся из самой команды. Новый
          сервер должен быть Debian/Ubuntu, минимум 2 CPU и 2 ГБ RAM, с доступом
          к pkgs.k8s.io и registry.k8s.io; Vinaire подготовит его (swap, модули
          ядра, containerd, пакеты нужной версии — как у вашего control-plane) и
          выполнит join. Перед этим проверяется, что имя хоста и product_uuid не
          совпадают с уже существующими нодами и что часы сервера не расходятся
          с вашими: расхождение ломает сертификаты и токены присоединения. Токен
          и хэш CA в логе скрываются.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Reset: если установка оборвалась на полпути
        </div>
        <div className="mt-1 text-text-muted">
          Прерванная установка оставляет сервер в неопределённом состоянии, и
          повторить её поверх нельзя. Если установка (создание кластера или
          добавление ноды) закончилась ошибкой, в окне появится «Reset this
          server…»: Vinaire снова спросит SSH-доступ, покажет отпечаток ключа и
          потребует ввести адрес сервера — это необратимо. Для kubeadm
          выполняется <span className="font-mono">kubeadm reset -f</span>, затем
          чистятся конфигурация CNI, правила iptables и остатки состояния
          Kubernetes; для k3s запускается его собственный uninstall-скрипт.
          После Reset сервер можно настраивать заново с нуля.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">Безопасность</div>
        <div className="mt-1 text-text-muted">
          Пароль, ключ и токен живут в памяти только на время операции: они не
          сохраняются на диск, не попадают в логи и в журнал действий (там
          только адрес, пользователь и тип входа). Установка идёт от root через
          официальный установщик k3s. Если Vinaire открыта не по HTTPS, форма
          откажется отправлять учётные данные (для локальной отладки есть{" "}
          <span className="font-mono">PROVISION_ALLOW_INSECURE=true</span>).
          Адреса 127.0.0.1 и адрес метаданных облака (169.254.169.254) запрещены
          как цель.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Если что-то пошло не так
        </div>
        <ul className="mt-1 list-disc pl-5 text-text-muted">
          <li>
            «k3s is already installed here» — на сервере уже есть k3s. Для
            чистого старта выполните на нём{" "}
            <span className="font-mono">k3s-agent-uninstall.sh</span> (или{" "}
            <span className="font-mono">k3s-uninstall.sh</span> для сервера).
          </li>
          <li>
            «can’t reach the cluster API» — новый сервер не видит адрес API:
            проверьте адрес, файрвол и порт 6443.
          </li>
          <li>
            «host key mismatch» — отпечаток сервера не совпал с подтверждённым:
            не продолжайте, пока не выясните причину.
          </li>
          <li>
            «Not allowed — adding nodes requires permission…» — у вашей учётной
            записи нет права <span className="font-mono">create</span> на{" "}
            <span className="font-mono">nodes</span> в кластере.
          </li>
          <li>
            Ошибка sudo — для пользователя без root нужен вход с паролем (он же
            пароль sudo) или sudo без пароля (NOPASSWD).
          </li>
          <li>
            Нода появилась, но остаётся NotReady — обычно не открыты порты между
            нодами (10250/tcp и 8472/udp для сети flannel).
          </li>
        </ul>
      </div>

      <div>
        <div className="font-semibold text-foreground">Как убрать ноду</div>
        <div className="mt-1 text-text-muted">
          Удаление ноды из Vinaire пока не делается. Вручную: выведите ноду из
          работы и удалите её из кластера, затем очистите сервер.
        </div>
        <Code>
          {`kubectl drain <имя-ноды> --ignore-daemonsets --delete-emptydir-data
kubectl delete node <имя-ноды>
# на самом сервере:
/usr/local/bin/k3s-agent-uninstall.sh`}
        </Code>
      </div>
    </div>
  );
}
