import assert from "node:assert/strict";
import test from "node:test";
import { parse } from "yaml";
import {
  THEME_CONFIGMAP,
  THEME_NAME,
  crc32,
  themeConfigMapYaml,
  themeVolume,
  themeZip,
} from "./keycloakTheme.ts";
import { KEYCLOAK_THEME_FILES } from "./keycloakThemeFiles.ts";

// Roadmap Phase 85b: the sign-in theme is generated from keycloak/theme/vinaire and handed out as a ConfigMap or a zip.

const enc = (s: string) => new TextEncoder().encode(s);

test("crc32 matches the standard check values", () => {
  assert.equal(crc32(enc("")), 0);
  assert.equal(crc32(enc("123456789")), 0xcbf43926);
  assert.equal(crc32(enc("a")), 0xe8b7be43);
  assert.equal(
    crc32(enc("The quick brown fox jumps over the lazy dog")),
    0x414fa339,
  );
});

test("crc32 is unsigned and sees every byte", () => {
  assert.ok(crc32(new Uint8Array(1000).fill(255)) >= 0);
  assert.notEqual(crc32(enc("abc")), crc32(enc("abd")));
  assert.notEqual(crc32(enc("ab")), crc32(enc("ba")));
});

test("the generated files are non-empty, relative and unique", () => {
  assert.ok(KEYCLOAK_THEME_FILES.length > 0);
  const seen = new Set<string>();
  for (const f of KEYCLOAK_THEME_FILES) {
    assert.ok(
      f.path && !f.path.startsWith("/") && !f.path.includes(".."),
      f.path,
    );
    assert.ok(!f.path.includes("\\"), f.path);
    assert.ok(f.content.length > 0, f.path);
    assert.ok(!seen.has(f.path), "duplicate " + f.path);
    seen.add(f.path);
  }
  assert.ok(seen.has("login/theme.properties"));
});

test("themeConfigMapYaml is a ConfigMap with flat keys and the caller's namespace", () => {
  const o = parse(themeConfigMapYaml("auth-ns"));
  assert.equal(o.kind, "ConfigMap");
  assert.equal(o.metadata.name, THEME_CONFIGMAP);
  assert.equal(o.metadata.namespace, "auth-ns");
  assert.equal(o.metadata.labels["app.kubernetes.io/managed-by"], "vinaire");
  assert.deepEqual(
    Object.keys(o.data).sort(),
    KEYCLOAK_THEME_FILES.map((f) => f.path.replace(/\//g, "__")).sort(),
  );
  for (const k of Object.keys(o.data)) assert.ok(!k.includes("/"), k);
  for (const f of KEYCLOAK_THEME_FILES) {
    assert.equal(o.data[f.path.replace(/\//g, "__")], f.content);
  }
});

test("a namespace string cannot add keys to the document", () => {
  const o = parse(themeConfigMapYaml("x\nkind: Secret\n"));
  assert.equal(o.kind, "ConfigMap");
  assert.equal(o.metadata.namespace, "x\nkind: Secret\n");
});

test("themeVolume points every key back at its real path, read-only", () => {
  const { volume, mount } = themeVolume();
  const cm = volume.configMap as {
    name: string;
    items: { key: string; path: string }[];
  };
  assert.equal(cm.name, THEME_CONFIGMAP);
  assert.equal(cm.items.length, KEYCLOAK_THEME_FILES.length);
  for (const it of cm.items) assert.equal(it.key.replace(/__/g, "/"), it.path);
  assert.equal(mount.readOnly, true);
  assert.equal(mount.mountPath, `/opt/keycloak/themes/${THEME_NAME}`);
  assert.equal(mount.name, volume.name);
});

function u16(b: Uint8Array, at: number) {
  return b[at] | (b[at + 1] << 8);
}
function u32(b: Uint8Array, at: number) {
  return (
    (b[at] | (b[at + 1] << 8) | (b[at + 2] << 16) | (b[at + 3] << 24)) >>> 0
  );
}

test("themeZip is a well-formed stored zip of vinaire/<path> with correct CRCs", () => {
  const z = themeZip();
  const n = KEYCLOAK_THEME_FILES.length;
  // end of central directory sits in the last 22 bytes
  const e = z.length - 22;
  assert.equal(u32(z, e), 0x06054b50);
  assert.equal(u16(z, e + 8), n);
  assert.equal(u16(z, e + 10), n);
  const cdSize = u32(z, e + 12);
  const cdOff = u32(z, e + 16);
  assert.equal(cdOff + cdSize, e);

  let c = cdOff;
  const dec = new TextDecoder();
  for (const f of KEYCLOAK_THEME_FILES) {
    assert.equal(u32(z, c), 0x02014b50);
    const crc = u32(z, c + 16);
    const size = u32(z, c + 24);
    const nameLen = u16(z, c + 28);
    const local = u32(z, c + 42);
    const name = dec.decode(z.subarray(c + 46, c + 46 + nameLen));
    assert.equal(name, `${THEME_NAME}/${f.path}`);
    assert.equal(crc, crc32(enc(f.content)));
    assert.equal(size, enc(f.content).length);
    // the local header agrees and the stored bytes are the file
    assert.equal(u32(z, local), 0x04034b50);
    assert.equal(u16(z, local + 8), 0); // stored
    const dataAt = local + 30 + u16(z, local + 26) + u16(z, local + 28);
    assert.equal(dec.decode(z.subarray(dataAt, dataAt + size)), f.content);
    c += 46 + nameLen;
  }
  assert.equal(c, e);
});

test("themeZip is deterministic and never contains a path that escapes the folder", () => {
  assert.deepEqual(themeZip(), themeZip());
  const text = new TextDecoder().decode(themeZip());
  assert.ok(!text.includes("../"));
});
