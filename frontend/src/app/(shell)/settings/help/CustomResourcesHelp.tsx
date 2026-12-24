"use client";

import { Code } from "./Code";

export function CustomResourcesHelp() {
  return (
    <div className="flex flex-col gap-5">
      <div>
        <div className="mb-1 text-[13px] font-semibold">
          Что такое кастомные ресурсы
        </div>
        <div className="text-xs text-text-muted">
          В Kubernetes «из коробки» есть встроенные типы объектов — Pod,
          Deployment, Service и так далее. Custom Resource Definition (CRD) —
          это способ добавить в кластер свой собственный тип объекта. Обычно CRD
          ставятся вместе с каким-то инструментом или оператором — например,
          Traefik, cert-manager, ArgoCD, Helm — и описывают то, чем этот
          инструмент управляет (правило маршрутизации, сертификат, приложение и
          т.д.), тем же способом, что и встроенные объекты: с помощью YAML и{" "}
          <span className="font-mono">kubectl get/describe</span>.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">Зачем это в Vinaire</div>
        <div className="mt-1 text-text-muted">
          Вкладка «Custom Resources» находит все CRD, которые реально
          установлены на подключённом кластере, и позволяет посмотреть их
          объекты в read-only режиме — так же, как вы смотрите Pods или
          Deployments, но для того, что добавил конкретно ваш кластер (например,
          маршруты Traefik или Applications ArgoCD), без необходимости открывать
          kubectl.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Пустой список объектов — это нормально
        </div>
        <div className="mt-1 text-text-muted">
          Если внутри конкретного типа ресурса ничего не показывается — это
          означает, что такой тип установлен (CRD есть), но объектов этого типа
          в кластере сейчас просто нет, а не то, что что-то сломано.
        </div>
      </div>

      <div>
        <div className="font-semibold text-foreground">
          Ошибка доступа при открытии конкретного типа
        </div>
        <div className="mt-1 text-text-muted">
          Список самих CRD виден благодаря правам на{" "}
          <span className="font-mono">customresourcedefinitions</span> в роли из
          раздела «Подключение кластера». Но чтобы посмотреть сами объекты
          внутри конкретного CRD, роли нужно отдельное разрешение на его
          API-группу — иначе кластер ответит ошибкой доступа именно при попытке
          открыть этот тип (сам список CRD при этом виден). Добавьте в
          ClusterRole ещё один блок с нужной группой, например:
        </div>
        <Code>
          {`  - apiGroups: ["cert-manager.io"]
    resources: ["*"]
    verbs: ["get", "list", "watch"]`}
        </Code>
        <div className="mt-1 text-text-muted">
          Группу и версию нужного CRD видно прямо в списке на вкладке «Custom
          Resources» (например,{" "}
          <span className="font-mono">hub.traefik.io/v1alpha1</span>).
        </div>
      </div>
    </div>
  );
}
