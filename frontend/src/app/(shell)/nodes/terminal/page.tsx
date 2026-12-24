"use client";

import Link from "next/link";
import { useCallback, useRef, useState } from "react";
import useSWR from "swr";
import { NodeShell } from "@/components/nodes/NodeShell";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { fetchNodeHostKey, getNodeTerminal } from "@/lib/api/nodeTerminal";
import type { HostKey } from "@/lib/api/provision";
import { useCurrentCluster } from "@/lib/clusterStore";
import { t } from "@/lib/i18n/translate";

const field =
  "rounded-md border border-border bg-surface-2 px-2.5 py-1.5 font-mono text-xs text-text";
const button =
  "rounded-md border border-border bg-surface-2 px-3 py-1.5 text-xs hover:bg-surface disabled:opacity-60";

export default function NodeTerminalPage() {
  const cluster = useCurrentCluster();
  const { data, error } = useSWR(["node-terminal", cluster], getNodeTerminal);
  const [host, setHost] = useState("");
  const [port, setPort] = useState("22");
  const [username, setUsername] = useState("");
  const [authType, setAuthType] = useState<"password" | "key">("password");
  const [secret, setSecret] = useState("");
  const [passphrase, setPassphrase] = useState("");
  const [key, setKey] = useState<HostKey | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // The login is never React state: it waits in a ref until the socket is open, is handed over once and
  // dropped. The state only says that a terminal is on the screen.
  const login = useRef<object | null>(null);
  const disconnect = useRef<HTMLButtonElement>(null);
  const leave = useCallback(() => disconnect.current?.focus(), []);
  const [open, setOpen] = useState(false);
  const [ended, setEnded] = useState(false);

  const address = host || data?.nodes[0]?.address || "";

  const takeLogin = useCallback(() => {
    const taken = login.current;
    login.current = null;
    return taken;
  }, []);

  async function check() {
    setBusy(true);
    setProblem(null);
    try {
      setKey(await fetchNodeHostKey(address, Number(port)));
    } catch (e) {
      setProblem(friendlyErrorMessage(e));
    } finally {
      setBusy(false);
    }
  }

  function connect() {
    if (!key) return;
    setEnded(false);
    login.current = {
      host: address,
      port: Number(port),
      username,
      auth:
        authType === "password"
          ? { type: "password", password: secret }
          : { type: "key", privateKey: secret, passphrase },
      hostKeyFingerprint: key.fingerprint,
    };
    setOpen(true);
    setSecret("");
    setPassphrase("");
  }

  return (
    <div className="flex flex-col gap-4 px-8 py-7">
      <div>
        <div className="font-mono text-xs text-text-faint">
          <Link href="/nodes">{t("Nodes")}</Link>
        </div>
        <h1 className="mt-1.5 text-lg font-semibold">{t("Node terminal")}</h1>
        <p className="mt-1 max-w-3xl text-xs text-text-muted">
          {t(
            "An SSH shell on a node of this cluster. What you may do there is what the SSH account may do on that machine, not your rights in the cluster. The login is not stored; opening and closing are audited, what you type is not.",
          )}
        </p>
      </div>

      {error && (
        <div className="text-sm text-err">{friendlyErrorMessage(error)}</div>
      )}
      {data && !data.enabled && (
        <div className="text-sm text-text-muted">
          {t(
            "The node terminal is switched off. An administrator can turn it on with the chart value nodeTerminal.enabled.",
          )}
        </div>
      )}

      {/* stays after the end: what the server or Vinaire said is on it */}
      {data?.enabled && open && (
        <>
          <div className="flex items-center gap-3 text-sm text-text-muted">
            <button
              ref={disconnect}
              type="button"
              className={button}
              onClick={() => {
                login.current = null;
                setOpen(false);
                setKey(null);
              }}
            >
              {ended ? t("Connect again") : t("Disconnect")}
            </button>
            {ended && t("The session has ended.")}
          </div>
          <NodeShell
            takeLogin={takeLogin}
            onClosed={() => setEnded(true)}
            onLeave={leave}
          />
        </>
      )}

      {data?.enabled && !open && (
        <div className="flex max-w-xl flex-col gap-2.5 rounded-[10px] border border-border bg-surface p-5">
          <label className="flex flex-col gap-1 text-xs text-text-muted">
            {t("Server")}
            <select
              className={field}
              value={address}
              onChange={(e) => {
                setHost(e.target.value);
                setKey(null);
              }}
            >
              {data.nodes.map((n) => (
                <option key={`${n.node}/${n.address}`} value={n.address}>
                  {n.node} — {n.address}
                  {n.controlPlane ? " (control-plane)" : ""}
                </option>
              ))}
            </select>
          </label>
          <label className="flex flex-col gap-1 text-xs text-text-muted">
            {t("SSH port")}
            <input
              className={field}
              value={port}
              inputMode="numeric"
              onChange={(e) => {
                setPort(e.target.value);
                setKey(null);
              }}
            />
          </label>
          <label className="flex flex-col gap-1 text-xs text-text-muted">
            {t("Username")}
            <input
              className={field}
              value={username}
              autoComplete="off"
              onChange={(e) => setUsername(e.target.value)}
            />
          </label>
          <label className="flex flex-col gap-1 text-xs text-text-muted">
            {t("Sign in with")}
            <select
              className={field}
              value={authType}
              onChange={(e) => {
                setAuthType(e.target.value as "password" | "key");
                setSecret("");
              }}
            >
              <option value="password">{t("Password")}</option>
              <option value="key">{t("Private key")}</option>
            </select>
          </label>
          {authType === "password" ? (
            <input
              className={field}
              type="password"
              aria-label={t("Password")}
              placeholder={t("Password")}
              autoComplete="off"
              value={secret}
              onChange={(e) => setSecret(e.target.value)}
            />
          ) : (
            <>
              <textarea
                className={`${field} h-28`}
                aria-label={t("Private key")}
                placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
                spellCheck={false}
                value={secret}
                onChange={(e) => setSecret(e.target.value)}
              />
              <input
                className={field}
                type="password"
                aria-label={t("Key passphrase")}
                placeholder={t("Key passphrase (if any)")}
                autoComplete="off"
                value={passphrase}
                onChange={(e) => setPassphrase(e.target.value)}
              />
            </>
          )}

          {key && (
            <div className="rounded-md border border-warn bg-surface-2 p-3 text-xs">
              <div>
                {t(
                  "Compare the server's key with the machine's own (ssh-keygen -lf on it) before you connect:",
                )}
              </div>
              <div className="mt-1.5 break-all font-mono">
                {key.address}
                <br />
                {key.keyType} {key.fingerprint}
              </div>
            </div>
          )}
          {problem && <div className="text-xs text-err">{problem}</div>}
          <div className="flex gap-2">
            {!key ? (
              <button
                type="button"
                className={button}
                disabled={busy || !address || !username || !secret}
                onClick={check}
              >
                {t("Check server key")}
              </button>
            ) : (
              <button
                type="button"
                className={button}
                disabled={!username || !secret}
                onClick={connect}
              >
                {t("The key matches — connect")}
              </button>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
