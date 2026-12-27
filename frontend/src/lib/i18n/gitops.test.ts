import assert from "node:assert/strict";
import test from "node:test";
import { gitopsRu } from "./gitops.ts";

test("the backend's GitOps messages are said in Russian", () => {
  for (const [en, ru] of [
    ["6 of 8 objects failed to apply", "не удалось применить объектов: 6 из 8"],
    [
      "1 of 2 objects differ from git — auto-sync is off; use Sync now",
      "отличаются от git объектов: 1 из 2 — автосинхронизация выключена, нажмите «Синхронизировать сейчас»",
    ],
    [
      "couldn't be checked or applied (a field the schema doesn't know at spec…; a value of the wrong type at data[…]; and 1 more); the details aren't shared between replicas",
      "не удалось проверить или применить (поле, которого нет в схеме в spec…; значение не того типа в data[…]; и ещё 1); подробности между репликами не передаются",
    ],
    [
      "couldn't be checked or applied (Invalid: FieldValueInvalid at metadata.labels); the details aren't shared between replicas",
      "не удалось проверить или применить (Invalid: FieldValueInvalid в metadata.labels); подробности между репликами не передаются",
    ],
    [
      "couldn't be checked or applied; the details aren't shared between replicas",
      "не удалось проверить или применить; подробности между репликами не передаются",
    ],
    [
      "manifests: k8s/a.yaml, line 9: not valid YAML or JSON",
      "манифесты: k8s/a.yaml, строка 9: это не корректный YAML или JSON",
    ],
    [
      "git: couldn't connect to the repository's server",
      "git: не удалось подключиться к серверу репозитория",
    ],
    [
      "2 of 3 objects couldn't be checked (5 more objects aren't listed)",
      "не удалось проверить объектов: 2 из 3 (ещё объектов не показано: 5)",
    ],
  ])
    assert.equal(gitopsRu(en), ru);
});

test("a message of an unknown shape is shown as received", () => {
  for (const s of ["something else happened", "constructor", ""])
    assert.equal(gitopsRu(s), s);
});
