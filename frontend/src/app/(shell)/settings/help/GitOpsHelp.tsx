"use client";

import { Code } from "./Code";

export function GitOpsHelp() {
  return (
    <div className="flex flex-col gap-5">
      <div>
        <div className="mb-1 text-[13px] font-semibold">Что такое GitOps</div>
        <div className="text-xs text-text-muted">
          Состояние кластера описано файлами в git, а специальный контроллер
          следит, чтобы кластер им соответствовал. В Vinaire режим задаётся для
          каждого кластера отдельно на странице GitOps (на странице кластеров
          есть кнопка «GitOps»). Пока режим «Off», пункта GitOps в меню нет.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">Native</div>
        <div className="mt-1 text-text-muted">
          Небольшая встроенная синхронизация — для кластеров без Argo CD. Вы
          добавляете источник: https-адрес репозитория, ветку или тег и папку с
          манифестами. Vinaire периодически читает репозиторий, сравнивает
          каждый объект с кластером и применяет то, что отличается. Показывается
          статус по каждому объекту, коммит, который проверен и применён, и
          кнопка Sync now.
        </div>
        <ul className="mt-2 list-disc pl-5 text-xs text-text-muted">
          <li>
            <span className="font-semibold">От чьего имени применяется.</span>{" "}
            Фоновая синхронизация идёт, когда никто не вошёл, поэтому ваш токен
            использовать нельзя, а от имени самой Vinaire она не применяет
            ничего — это дало бы любому, кто может добавить источник, права
            Vinaire. Вместо этого при создании источника вы даёте токен
            отдельного ServiceAccount; права этого аккаунта и есть всё, что
            репозиторий сможет сделать. Страница покажет, от чьего имени идёт
            синхронизация, и предупредит, если это cluster-admin.
          </li>
          <li>
            <span className="font-semibold">Автоприменение.</span> Включено —
            каждое изменение в git применяется, а ручные правки того, чем
            управляет git, возвращаются. Выключено — Vinaire только сообщает о
            расхождениях, применяет по Sync now.
          </li>
          <li>
            <span className="font-semibold">Забирать поля у других.</span> Без
            этой опции поле, изменённое через kubectl или другим контроллером,
            показывается как конфликт и не затирается. Включите её, чтобы git
            был единственным источником правды.
          </li>
          <li>
            <span className="font-semibold">Удаления нет.</span> Объект,
            убранный из git, из кластера не удаляется: он помечается «removed
            from git — still in the cluster». Удалять придётся самим.
          </li>
          <li>
            <span className="font-semibold">Тома StatefulSet.</span> Если
            применение убрало бы поды StatefulSet, тома которых при этом
            удаляются (whenScaled: Delete), автоматическая синхронизация его не
            применяет и ждёт вас, а Sync now сначала спрашивает.
          </li>
          <li>
            <span className="font-semibold">Несколько реплик.</span> Результат
            синхронизации одинаков на всех; тексты ошибок при этом не
            передаются, видны их причина и место: вид ошибки и поля, файл и
            строка манифеста, причина сбоя git, поле, которого нет в схеме,
            значение не того типа, неизвестный кластеру вид объекта. Полный
            текст покажет kubectl apply --server-side --dry-run=server -n и
            namespace источника в копии репозитория (без -n kubectl возьмёт свой
            текущий namespace и может не увидеть конфликт); файл, в котором
            назван другой namespace, проверяется отдельно, без -n. Давно не
            обновлявшийся результат показывается как Pending.
          </li>
          <li>
            Читаются только файлы .yaml/.yml/.json (kustomize и Helm-шаблоны
            здесь не раскрываются), порядок: Namespaces, затем CRD, затем всё
            остальное. Приватный репозиторий — токен только на чтение; он, как и
            токен ServiceAccount, хранится зашифрованным и больше не
            показывается.
          </li>
        </ul>
        <Code>
          {`kubectl create serviceaccount gitops -n <ns>
kubectl create role gitops -n <ns> --verb=get,list,create,patch,update \
  --resource=configmaps,services,deployments.apps
kubectl create rolebinding gitops -n <ns> --role=gitops --serviceaccount=<ns>:gitops
kubectl create token gitops -n <ns> --duration=8760h`}
        </Code>
      </div>

      <div>
        <div className="font-semibold text-foreground">Argo CD</div>
        <div className="mt-1 text-text-muted">
          Если Argo CD уже стоит в кластере (его можно поставить из Marketplace,
          репозиторий <span className="font-mono">argo</span>), этот режим
          показывает его Application — синхронизацию и здоровье — и даёт Sync
          now и создание Application по шаблону. Всё это идёт от вашего имени,
          права решает RBAC. Sync now спрашивает, если может удалить тома
          StatefulSet; автоматическую синхронизацию самого Argo CD Vinaire ни
          остановить, ни проверить не может. Шаблон Application в Vinaire её не
          включает; в уже созданных Application она остаётся как была. Если
          выбрать Native там, где Argo CD найден, будет предупреждение: два
          контроллера на одном кластере могут перезаписывать друг друга.
        </div>
      </div>
    </div>
  );
}
