// The GitOps messages the backend composes (internal/gitops), put into Russian on
// the page by their known shapes; the API stays as it is. No imports, so Node's
// test runner loads it as it stands. A shape that isn't known is shown as received.

const fixed: Record<string, string> = {
  // shared between replicas: internal/gitops/cause.go and shared.go
  "a field the schema doesn't know": "поле, которого нет в схеме",
  "a value of the wrong type": "значение не того типа",
  "the manifest doesn't match the schema": "манифест не соответствует схеме",
  "the cluster doesn't serve this kind — is its CustomResourceDefinition installed?":
    "кластер не обслуживает этот вид объектов — установлен ли его CustomResourceDefinition?",
  "the cluster's API discovery failed":
    "не удалось получить список типов API кластера",
  "the repository's host name couldn't be resolved (DNS)":
    "имя сервера репозитория не разрешается (DNS)",
  "TLS with the repository's server failed (certificate or handshake)":
    "не удалось установить TLS с сервером репозитория (сертификат или рукопожатие)",
  "the repository's server didn't answer in time (timeout)":
    "сервер репозитория не ответил вовремя (таймаут)",
  "couldn't connect to the repository's server":
    "не удалось подключиться к серверу репозитория",
  "the repository couldn't be read": "репозиторий не удалось прочитать",
  "access denied: the repository needs a (valid) access token":
    "доступ запрещён: репозиторию нужен (действующий) токен доступа",
  "not valid YAML or JSON": "это не корректный YAML или JSON",
  "a document without apiVersion/kind": "документ без apiVersion/kind",
  "an object without metadata.name": "объект без metadata.name",
  "generateName can't be synced": "generateName синхронизировать нельзя",
  "an object is defined twice": "объект определён дважды",
  "too many objects": "слишком много объектов",
  "a List with malformed items": "List с некорректными элементами",
  "the files couldn't be read as Kubernetes manifests":
    "файлы не удалось прочитать как манифесты Kubernetes",
  // the source
  "the cluster is no longer registered": "кластер больше не зарегистрирован",
  "couldn't set up the client for the cluster":
    "не удалось создать клиент для кластера",
  "the sync was interrupted by an internal error":
    "синхронизацию прервала внутренняя ошибка",
  "no replica has reported a check of this source for too long, so what the last one found is no longer shown":
    "ни одна реплика слишком давно не сообщала о проверке этого источника, поэтому найденное в последний раз больше не показывается",
  "the status shared between replicas can't be read, so what the last sync found is unknown here":
    "общий для реплик статус не читается, поэтому результат последней синхронизации здесь неизвестен",
  "waits for a person: applying removes pods and deletes their volume claims (PVC). Use Sync now and confirm.":
    "ждёт решения человека: применение уберёт поды и удалит их тома (PVC). Нажмите «Синхронизировать сейчас» и подтвердите.",
  // warnings
  "This source applies as a cluster-admin: whatever the repository says, it can create or change anything in the cluster. Prefer a ServiceAccount limited to what this repository should manage.":
    "Этот источник применяет манифесты с правами cluster-admin: что бы ни было написано в репозитории, он может создать или изменить в кластере что угодно. Лучше дайте ServiceAccount только те права, что нужны этому репозиторию.",
  "Argo CD is installed on this cluster. Running native sync here as well means two controllers apply to the same cluster and can overwrite each other — use Argo CD mode instead, or make sure they manage different objects.":
    "В этом кластере установлен Argo CD. Если включить здесь ещё и встроенную синхронизацию, два контроллера будут применять изменения в один кластер и могут затирать друг друга — используйте режим Argo CD или убедитесь, что они управляют разными объектами.",
};

const takeOver: Record<string, string> = {
  'enable "take over" on the source to let it adopt those fields':
    "включите «забирать поля» у источника, чтобы он забрал эти поля",
  'enable "take over" on the source to let it overwrite fields other tools changed':
    "включите «забирать поля» у источника, чтобы он перезаписал поля, изменённые другими инструментами",
  'if other tools set these fields, enable "take over" on the source':
    "если эти поля задают другие инструменты, включите «забирать поля» у источника",
};

const known = (s: string) => (Object.hasOwn(fixed, s) ? fixed[s] : undefined);

// "Invalid: FieldValueInvalid at spec.replicas; and 2 more" — reasons and types
// are Kubernetes' own names and stay.
function cause(text: string): string {
  return text
    .split("; ")
    .map((part) => {
      const reason = part.match(/^([A-Za-z]+): (.+)$/);
      const [head, body] = reason ? [`${reason[1]}: `, reason[2]] : ["", part];
      const more = body.match(/^and (\d+) more$/);
      if (more) return `${head}и ещё ${more[1]}`;
      const whole = known(body);
      if (whole) return head + whole;
      const at = body.match(/^(.+?) at (\S+)$/);
      if (at) return `${head}${known(at[1]) ?? at[1]} в ${at[2]}`;
      return head + body;
    })
    .join("; ");
}

const paren = (text?: string) => (text ? ` (${cause(text)})` : "");

type Shape = [RegExp, (m: RegExpMatchArray) => string];

const shapes: Shape[] = [
  [
    /^([\s\S]*) \((\d+) more objects aren't listed\)$/,
    (m) => `${gitopsRu(m[1])} (ещё объектов не показано: ${m[2]})`,
  ],
  [
    /^(\d+) of (\d+) objects failed to apply$/,
    (m) => `не удалось применить объектов: ${m[1]} из ${m[2]}`,
  ],
  [
    /^(\d+) of (\d+) objects couldn't be checked$/,
    (m) => `не удалось проверить объектов: ${m[1]} из ${m[2]}`,
  ],
  [
    /^(\d+) of (\d+) objects differ from git; (\d+) wait for a person, because applying would delete volume claims — use Sync now and confirm$/,
    (m) =>
      `отличаются от git объектов: ${m[1]} из ${m[2]}; ждут решения человека: ${m[3]}, потому что применение удалит тома (PVC) — нажмите «Синхронизировать сейчас» и подтвердите`,
  ],
  [
    /^(\d+) of (\d+) objects differ from git( — auto-sync is off; use Sync now)?$/,
    (m) =>
      `отличаются от git объектов: ${m[1]} из ${m[2]}` +
      (m[3]
        ? " — автосинхронизация выключена, нажмите «Синхронизировать сейчас»"
        : ""),
  ],
  [
    /^the cluster didn't accept the change(?: \((.*)\))? — (if other tools .*)$/,
    (m) =>
      `кластер не принял изменение${paren(m[1])} — ${takeOver[m[2]] ?? m[2]}`,
  ],
  [
    /^couldn't be checked or applied(?: \((.*)\))?; the details aren't shared between replicas$/,
    (m) =>
      `не удалось проверить или применить${paren(m[1])}; подробности между репликами не передаются`,
  ],
  [
    /^([\s\S]*) — (enable "take over" on the source [^—]*)$/,
    (m) => `${m[1]} — ${takeOver[m[2]] ?? m[2]}`,
  ],
  [
    /^(?:not applied, the volume claims couldn't be checked|couldn't check what happens to the volume claims): ([\s\S]*)$/,
    (m) =>
      `не удалось проверить, что станет с томами (PVC), объект не применён: ${m[1]}`,
  ],
  [
    /^the cluster doesn't serve ([^:]+): ([\s\S]*)$/,
    (m) => `кластер не обслуживает ${m[1]}: ${m[2]}`,
  ],
  [
    /^couldn't ask the cluster whether it serves ([^:]+): ([\s\S]*)$/,
    (m) => `не удалось спросить кластер, обслуживает ли он ${m[1]}: ${m[2]}`,
  ],
  [/^git: ([\s\S]*)$/, (m) => `git: ${gitopsRu(m[1])}`],
  [/^manifests: ([\s\S]*)$/, (m) => `манифесты: ${gitopsRu(m[1])}`],
  [
    /^(.+), line (\d+): (.+)$/,
    (m) => `${m[1]}, строка ${m[2]}: ${known(m[3]) ?? m[3]}`,
  ],
  [
    /^The cluster doesn't accept this source's ServiceAccount token \(([\s\S]*)\); syncing will fail until it is replaced\.$/,
    (m) =>
      `Кластер не принимает токен ServiceAccount этого источника (${m[1]}); синхронизация не пойдёт, пока его не заменят.`,
  ],
];

export function gitopsRu(message: string): string {
  const whole = known(message);
  if (whole) return whole;
  for (const [shape, say] of shapes) {
    const m = message.match(shape);
    if (m) return say(m);
  }
  return message;
}
