import assert from "node:assert/strict";
import test from "node:test";
import { readAlertIds, rememberRead } from "./readAlerts.ts";
import {
  getLang,
  getServerLang,
  initLang,
  setLang,
  subscribeLang,
} from "./i18n/state.ts";
import { copyText } from "./clipboard.ts";

// A small fake of the browser parts these modules touch. The app forbids web storage, so cookies are all there is.

type Jar = Map<string, string>;
function installDocument(jar: Jar, extra: Record<string, unknown> = {}) {
  const doc = {
    get cookie() {
      return [...jar].map(([k, v]) => `${k}=${v}`).join("; ");
    },
    set cookie(line: string) {
      const [pair] = line.split(";");
      const i = pair.indexOf("=");
      jar.set(pair.slice(0, i).trim(), pair.slice(i + 1));
    },
    documentElement: { lang: "" },
    ...extra,
  };
  Object.defineProperty(globalThis, "document", {
    value: doc,
    configurable: true,
    writable: true,
  });
  return doc;
}
function removeDocument() {
  Reflect.deleteProperty(globalThis, "document");
}
function setNavigator(v: unknown) {
  Object.defineProperty(globalThis, "navigator", {
    value: v,
    configurable: true,
    writable: true,
  });
}

test("readAlerts without a document is empty", () => {
  removeDocument();
  assert.deepEqual(readAlertIds(), []);
});

test("rememberRead stores ids, de-duplicates, newest first, and caps the list", () => {
  const jar: Jar = new Map();
  installDocument(jar);
  assert.deepEqual(readAlertIds(), []);
  assert.deepEqual(rememberRead(["a", "b"]), ["a", "b"]);
  assert.deepEqual(rememberRead(["c", "a"]), ["c", "a", "b"]);
  assert.deepEqual(readAlertIds(), ["c", "a", "b"]);
  const many = Array.from({ length: 100 }, (_, i) => `id${i}`);
  assert.equal(rememberRead(many).length, 40);
  assert.equal(readAlertIds().length, 40);
  removeDocument();
});

test("readAlertIds ignores a damaged or hostile cookie", () => {
  for (const raw of [
    "not json",
    "%E0%A4%A", // bad percent-encoding
    encodeURIComponent('{"a":1}'),
    encodeURIComponent("null"),
    encodeURIComponent('"str"'),
  ]) {
    installDocument(new Map([["vinaire_alerts_read", raw]]));
    assert.deepEqual(readAlertIds(), [], raw);
  }
  installDocument(
    new Map([
      [
        "vinaire_alerts_read",
        encodeURIComponent('["ok",1,null,{"x":1},"also"]'),
      ],
    ]),
  );
  assert.deepEqual(readAlertIds(), ["ok", "also"]);
  removeDocument();
});

test("an id with cookie-breaking characters survives a round trip without adding cookies", () => {
  const jar: Jar = new Map();
  installDocument(jar);
  const evil = 'x; path=/; evil=1\n"q"';
  rememberRead([evil]);
  assert.deepEqual([...jar.keys()], ["vinaire_alerts_read"]);
  assert.deepEqual(readAlertIds(), [evil]);
  removeDocument();
});

test("language: the static render is English, and the server never has another", () => {
  removeDocument();
  setLang("en");
  assert.equal(getLang(), "en");
  assert.equal(getServerLang(), "en");
});

test("setLang remembers the choice in a cookie and tells subscribers", () => {
  const jar: Jar = new Map();
  const doc = installDocument(jar);
  setNavigator({ language: "en-US" });
  let calls = 0;
  const off = subscribeLang(() => calls++);
  const before = calls;
  setLang("ru");
  assert.equal(getLang(), "ru");
  assert.equal(jar.get("vinaire_lang"), "ru");
  assert.equal(doc.documentElement.lang, "ru");
  assert.equal(calls, before + 1);
  off();
  setLang("en");
  assert.equal(calls, before + 1); // unsubscribed
  removeDocument();
});

test("initLang prefers the saved cookie, else the browser language", () => {
  setLang("en");
  installDocument(new Map([["vinaire_lang", "ru"]]));
  setNavigator({ language: "en-US" });
  initLang();
  assert.equal(getLang(), "ru");

  setLang("en");
  installDocument(new Map());
  setNavigator({ language: "RU-ru" });
  initLang();
  assert.equal(getLang(), "ru");

  setLang("ru");
  installDocument(new Map());
  setNavigator({ language: "de-DE" });
  initLang();
  assert.equal(getLang(), "en");
  removeDocument();
});

test("initLang does not believe a cookie that is not en or ru", () => {
  for (const v of ["fr", "EN", "<script>", ""]) {
    setLang("en");
    installDocument(new Map([["vinaire_lang", v]]));
    setNavigator({ language: "en" });
    initLang();
    assert.equal(getLang(), "en", v);
  }
  removeDocument();
});

test("initLang with a missing navigator language falls back to English", () => {
  setLang("ru");
  installDocument(new Map());
  setNavigator({});
  initLang();
  assert.equal(getLang(), "en");
  removeDocument();
});

test("initLang outside a browser does nothing", () => {
  setLang("ru");
  removeDocument();
  initLang();
  assert.equal(getLang(), "ru");
  setLang("en");
});

type FakeEl = {
  value: string;
  selected: boolean;
  attrs: Record<string, string>;
  style: Record<string, string>;
  select(): void;
  setAttribute(k: string, v: string): void;
};
function fakeBrowser(opts: {
  secure: boolean;
  clipboard?: (t: string) => Promise<void>;
  exec?: () => boolean;
}) {
  const appended: FakeEl[] = [];
  const removed: FakeEl[] = [];
  installDocument(new Map(), {
    createElement: () => {
      const el: FakeEl = {
        value: "",
        selected: false,
        attrs: {},
        style: {},
        select() {
          this.selected = true;
        },
        setAttribute(k, v) {
          this.attrs[k] = v;
        },
      };
      return el;
    },
    body: {
      appendChild: (e: FakeEl) => appended.push(e),
      removeChild: (e: FakeEl) => removed.push(e),
    },
    execCommand: opts.exec ?? (() => true),
  });
  Object.defineProperty(globalThis, "window", {
    value: { isSecureContext: opts.secure },
    configurable: true,
    writable: true,
  });
  setNavigator(
    opts.clipboard ? { clipboard: { writeText: opts.clipboard } } : {},
  );
  return { appended, removed };
}

test("copyText uses the async clipboard in a secure context", async () => {
  let got = "";
  const b = fakeBrowser({
    secure: true,
    clipboard: async (t) => void (got = t),
  });
  assert.equal(await copyText("hello"), true);
  assert.equal(got, "hello");
  assert.equal(b.appended.length, 0);
});

test("copyText falls back to a hidden field on plain http, and cleans it up", async () => {
  const b = fakeBrowser({
    secure: false,
    clipboard: async () => assert.fail("must not be used"),
  });
  assert.equal(await copyText("pw ${x}\n'\""), true);
  assert.equal(b.appended.length, 1);
  assert.equal(b.appended[0].value, "pw ${x}\n'\"");
  assert.equal(b.appended[0].attrs.readonly, "");
  assert.equal(b.appended[0].selected, true);
  assert.deepEqual(b.removed, b.appended);
});

test("copyText falls back when the async API rejects, and reports failure honestly", async () => {
  fakeBrowser({
    secure: true,
    clipboard: async () => Promise.reject(new Error("denied")),
    exec: () => true,
  });
  assert.equal(await copyText("x"), true);
  const b = fakeBrowser({ secure: false, exec: () => false });
  assert.equal(await copyText("x"), false);
  assert.equal(b.removed.length, 1);
  const c = fakeBrowser({
    secure: false,
    exec: () => {
      throw new Error("no");
    },
  });
  assert.equal(await copyText("x"), false);
  assert.equal(c.removed.length, 1); // the field is removed even when copying throws
});
