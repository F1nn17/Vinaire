"use client";

import { useState } from "react";
import { addCluster } from "@/lib/api/clusters";
import { applyErrorMessage } from "@/components/editor/useYamlApply";
import { inputClass } from "@/components/ssh/shared";
import { NameField, ErrorBox } from "./shared";

export function TokenPanel({
  onAdded,
  onClose,
}: {
  onAdded: () => void;
  onClose: () => void;
}) {
  const [name, setName] = useState("");
  const [server, setServer] = useState("");
  const [token, setToken] = useState("");
  const [caData, setCaData] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function add() {
    setBusy(true);
    setError(null);
    try {
      await addCluster({
        name: name.trim(),
        server: server.trim(),
        token: token.trim(),
        caData: caData.trim() || undefined,
      });
      setToken("");
      onAdded();
      onClose();
    } catch (err) {
      setError(applyErrorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <NameField value={name} onChange={setName} />
      <label className="flex flex-col gap-1.5 text-xs text-text-muted">
        Server URL
        <input
          aria-label="Server URL"
          value={server}
          onChange={(e) => setServer(e.target.value)}
          placeholder="https://10.0.0.20:6443"
          className={inputClass}
        />
      </label>
      <label className="flex flex-col gap-1.5 text-xs text-text-muted">
        ServiceAccount token
        <textarea
          aria-label="ServiceAccount token"
          rows={3}
          autoComplete="off"
          spellCheck={false}
          value={token}
          onChange={(e) => setToken(e.target.value)}
          placeholder="kubectl create token <serviceaccount> -n <namespace> --duration=..."
          className={inputClass}
        />
      </label>
      <label className="flex flex-col gap-1.5 text-xs text-text-muted">
        CA certificate (optional, PEM)
        <textarea
          aria-label="CA certificate"
          rows={3}
          spellCheck={false}
          value={caData}
          onChange={(e) => setCaData(e.target.value)}
          placeholder="-----BEGIN CERTIFICATE-----"
          className={inputClass}
        />
        {!caData.trim() && (
          <span className="text-[11px] text-warn">
            No CA certificate — TLS certificate verification will be skipped for
            this cluster.
          </span>
        )}
      </label>
      <ErrorBox message={error} />
      <div className="flex justify-end">
        <button
          type="button"
          onClick={() => void add()}
          disabled={!name.trim() || !server.trim() || !token.trim() || busy}
          className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
        >
          {busy ? "Connecting…" : "Add cluster"}
        </button>
      </div>
    </div>
  );
}
