"use client";

import { useState } from "react";
import {
  importKubeconfig,
  previewKubeconfig,
  type KubeconfigPreview,
} from "@/lib/api/clusters";
import type { ClusterType } from "@/lib/types";
import { applyErrorMessage } from "@/components/editor/useYamlApply";
import { inputClass } from "@/components/ssh/shared";
import { TypeSelect, NameField, ErrorBox, AdminWarning } from "./shared";

export function KubeconfigPanel({
  onAdded,
  onClose,
}: {
  onAdded: () => void;
  onClose: () => void;
}) {
  const [text, setText] = useState("");
  const [context, setContext] = useState("");
  const [preview, setPreview] = useState<KubeconfigPreview | null>(null);
  const [name, setName] = useState("");
  const [type, setType] = useState<ClusterType | "">("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function check(ctx?: string) {
    setBusy(true);
    setError(null);
    try {
      const p = await previewKubeconfig(text, ctx);
      setPreview(p);
      setContext(p.selected || ctx || "");
      if (!name && p.selected) setName(p.selected);
    } catch (err) {
      setPreview(null);
      setError(applyErrorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  async function add() {
    setBusy(true);
    setError(null);
    try {
      await importKubeconfig({
        name: name.trim(),
        kubeconfig: text,
        context: context || undefined,
        type: type || undefined,
      });
      setText("");
      onAdded();
      onClose();
    } catch (err) {
      setError(applyErrorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  async function onFile(file: File | undefined) {
    if (!file) return;
    setText(await file.text());
    setPreview(null);
  }

  return (
    <div className="flex flex-col gap-4">
      <label className="flex flex-col gap-1.5 text-xs text-text-muted">
        Kubeconfig
        <textarea
          aria-label="Kubeconfig"
          rows={8}
          spellCheck={false}
          autoComplete="off"
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            setPreview(null);
          }}
          placeholder="apiVersion: v1&#10;kind: Config&#10;…"
          className={inputClass}
        />
      </label>
      <label className="flex items-center gap-2 text-xs text-text-muted">
        …or upload a file
        <input
          type="file"
          aria-label="Upload kubeconfig"
          onChange={(e) => void onFile(e.target.files?.[0])}
          className="text-xs"
        />
      </label>
      <div className="text-[11px] text-text-faint">
        Certificates and tokens must be inline in the file. Exec/auth-provider
        plugins and file references are refused — they would run commands or
        read files on the Vinaire machine.
      </div>

      {!preview && (
        <div className="flex justify-end">
          <button
            type="button"
            onClick={() => void check()}
            disabled={!text.trim() || busy}
            className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
          >
            {busy ? "Checking…" : "Check"}
          </button>
        </div>
      )}

      {preview && (
        <>
          {preview.contexts.length > 1 && (
            <label className="flex flex-col gap-1.5 text-xs text-text-muted">
              Context
              <select
                aria-label="Context"
                value={context}
                onChange={(e) => void check(e.target.value)}
                className={inputClass}
              >
                {preview.contexts.map((c) => (
                  <option key={c} value={c}>
                    {c}
                  </option>
                ))}
              </select>
            </label>
          )}
          {preview.problem ? (
            <ErrorBox message={preview.problem} />
          ) : (
            <>
              <div className="rounded-lg border border-border bg-surface-2 p-3 text-xs">
                <div className="font-mono">{preview.server}</div>
                <div className="mt-1 text-text-muted">
                  credential: {preview.credentialKind}
                </div>
              </div>
              {preview.insecureTls && (
                <div className="rounded-lg border border-warn/30 bg-surface-2 p-3 text-xs text-warn">
                  This kubeconfig turns TLS verification off for the cluster.
                </div>
              )}
              {preview.credentialKind === "client-certificate" && (
                <AdminWarning />
              )}
              <NameField value={name} onChange={setName} />
              <TypeSelect value={type} onChange={setType} />
              <div className="flex justify-end">
                <button
                  type="button"
                  onClick={() => void add()}
                  disabled={!name.trim() || busy}
                  className="rounded-lg bg-accent px-3.5 py-2 text-[12.5px] font-semibold text-white disabled:opacity-60"
                >
                  {busy ? "Connecting…" : "Add cluster"}
                </button>
              </div>
            </>
          )}
        </>
      )}
      <ErrorBox message={error} />
    </div>
  );
}
