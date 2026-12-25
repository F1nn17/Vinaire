"use client";

import { useState } from "react";
import { friendlyErrorMessage } from "@/lib/api/errors";
import {
  saveGroupRoles,
  useGroupRoles,
  type GroupRule,
} from "@/lib/api/keycloak";
import { ConfirmModal } from "@/components/ui/ConfirmModal";

const input =
  "rounded-lg border border-border bg-surface px-3 py-1.75 font-mono text-xs outline-none placeholder:text-text-faint";

type Row = { group: string; role: string; namespaces: string };

function toRows(rules: GroupRule[]): Row[] {
  return rules.map((r) => ({
    group: r.group,
    role: r.role,
    namespaces: (r.namespaces ?? []).join(", "),
  }));
}

function toRules(rows: Row[]): GroupRule[] {
  return rows
    .filter((r) => r.group.trim() !== "")
    .map((r) => {
      const ns = r.namespaces
        .split(/[\s,]+/)
        .map((n) => n.trim())
        .filter(Boolean);
      return {
        group: r.group.trim(),
        role: r.role,
        ...(ns.length ? { namespaces: ns } : {}),
      };
    });
}

// Roadmap Phase 127: "people in this group of the provider get this role". Vinaire only ever binds the chart's reader and viewer
// roles; the rules apply at each person's next sign-in or renewal.
export function GroupRoles() {
  const { data, error, mutate } = useGroupRoles();
  const [rows, setRows] = useState<Row[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [msg, setMsg] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [asking, setAsking] = useState(false);

  if (error || !data) return null;
  const shown = rows ?? toRows(data.rules);
  const edit = (i: number, patch: Partial<Row>) =>
    setRows(shown.map((r, j) => (j === i ? { ...r, ...patch } : r)));

  async function save() {
    setBusy(true);
    setErr(null);
    setMsg(null);
    try {
      const r = await saveGroupRoles(toRules(shown));
      setAsking(false);
      setRows(null);
      await mutate();
      setMsg(
        `Saved ${r.rules.length} rule(s). They apply at each person's next sign-in or renewal.`,
      );
    } catch (e) {
      setErr(friendlyErrorMessage(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="rounded-[10px] border border-border bg-surface p-5">
      <div className="text-[13px] font-semibold">Groups and roles</div>
      <div className="mt-1 text-[11px] text-text-faint">
        People who belong to a group at the identity provider get one of this
        chart&apos;s roles: <span className="font-mono">reader</span> (only
        looks) or <span className="font-mono">viewer</span> (not read-only:
        reads Secrets, opens a shell). Cluster-wide, or only in the namespaces
        you list. Vinaire binds nothing wider. The groups are read from the
        claim <span className="font-mono">{data.claim}</span> and are checked
        again at every renewal, so leaving a group removes the role.
      </div>
      {!data.available ? (
        <div className="mt-3 text-xs text-text-muted">
          Not available here: {data.reason}
        </div>
      ) : (
        <>
          <div className="mt-3 flex flex-col gap-2">
            {shown.map((r, i) => (
              <div key={i} className="flex flex-wrap items-center gap-2">
                <input
                  className={input}
                  placeholder="group, e.g. team/ops"
                  aria-label="Group"
                  value={r.group}
                  onChange={(e) => edit(i, { group: e.target.value })}
                />
                <select
                  className={input}
                  aria-label="Role"
                  value={r.role}
                  onChange={(e) => edit(i, { role: e.target.value })}
                >
                  {data.roles.map((x) => (
                    <option key={x} value={x}>
                      {x}
                    </option>
                  ))}
                </select>
                <input
                  className={input}
                  placeholder="namespaces (empty = cluster-wide)"
                  aria-label="Namespaces"
                  value={r.namespaces}
                  onChange={(e) => edit(i, { namespaces: e.target.value })}
                />
                <button
                  type="button"
                  className="rounded-lg border border-border px-2.5 py-1 text-[11px] text-err hover:border-err"
                  onClick={() => setRows(shown.filter((_, j) => j !== i))}
                >
                  Remove
                </button>
              </div>
            ))}
            {shown.length === 0 && (
              <div className="text-xs text-text-muted">No rules.</div>
            )}
          </div>
          <div className="mt-3 flex items-center gap-2">
            <button
              type="button"
              className="rounded-lg border border-border px-3 py-1.5 text-xs hover:border-accent"
              onClick={() =>
                setRows([
                  ...shown,
                  {
                    group: "",
                    role: data.roles[0] ?? "reader",
                    namespaces: "",
                  },
                ])
              }
            >
              Add a rule
            </button>
            <button
              type="button"
              disabled={busy}
              className="rounded-lg bg-accent px-3 py-1.5 text-xs font-medium text-accent-fg disabled:opacity-40"
              onClick={() => {
                setErr(null);
                setAsking(true);
              }}
            >
              Save rules
            </button>
          </div>
        </>
      )}
      {msg && <div className="mt-2 text-xs text-text-muted">{msg}</div>}
      {err && !asking && <div className="mt-2 text-xs text-err">{err}</div>}
      <ConfirmModal
        open={asking}
        title="Save the group rules?"
        message="These rules replace the saved ones. A person whose group loses its rule loses that role at their next sign-in or renewal — you too, if your rights come from a group."
        confirmLabel="Save rules"
        busy={busy}
        error={err}
        onConfirm={() => void save()}
        onCancel={() => {
          setErr(null);
          setAsking(false);
        }}
      />
    </div>
  );
}
