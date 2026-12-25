"use client";

import { useState } from "react";
import { ConfirmModal } from "@/components/ui/ConfirmModal";
import { friendlyErrorMessage } from "@/lib/api/errors";
import { revokeSession, useSessions } from "@/lib/api/keycloak";
import { t } from "@/lib/i18n/translate";

// Who is signed in, and a way to end a session.
export function SessionsList() {
  const { data, error, mutate } = useSessions();
  const [busy, setBusy] = useState<string | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [unconfirmed, setUnconfirmed] = useState(false);
  const [ending, setEnding] = useState<{ ref: string; who: string } | null>(
    null,
  );

  async function end(ref: string) {
    setBusy(ref);
    setErr(null);
    setUnconfirmed(false);
    try {
      const res = await revokeSession(ref);
      setUnconfirmed(res?.status === "unconfirmed");
      await mutate();
    } catch (e) {
      setErr(friendlyErrorMessage(e));
    } finally {
      setBusy(null);
      setEnding(null);
    }
  }

  if (error || !data) return null;
  return (
    <div className="rounded-[10px] border border-border bg-surface p-5">
      <div className="text-[13px] font-semibold">Signed-in sessions</div>
      <div className="mt-1 text-[11px] text-text-faint">
        {data.shared
          ? "Sessions are kept sealed in a Secret, shared by every replica, and survive a restart."
          : "Sessions are kept in this pod's memory: a restart signs everyone out, and only one replica can run."}
      </div>
      {data.sessions.length === 0 ? (
        <div className="mt-3 text-xs text-text-muted">No sessions.</div>
      ) : (
        <table className="mt-3 w-full text-xs">
          <thead className="text-left text-text-faint">
            <tr>
              <th className="py-1 font-normal">Who</th>
              <th className="py-1 font-normal">Until</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {data.sessions.map((s) => (
              <tr key={s.ref} className="border-t border-border">
                <td className="py-1.5 font-mono">
                  {s.username || s.owner}
                  {s.current && (
                    <span className="ml-2 rounded bg-surface-2 px-1.5 py-0.5 text-[10px] text-accent-text">
                      this session
                    </span>
                  )}
                </td>
                <td className="py-1.5 text-text-muted">
                  {new Date(s.expiresAt).toLocaleString()}
                </td>
                <td className="py-1.5 text-right">
                  <button
                    type="button"
                    disabled={s.current || busy === s.ref}
                    onClick={() =>
                      setEnding({ ref: s.ref, who: s.username || s.owner })
                    }
                    className="rounded-lg border border-border px-2.5 py-1 text-[11px] text-err hover:border-err disabled:opacity-40"
                  >
                    End session
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {err && <div className="mt-2 text-xs text-err">{err}</div>}
      {unconfirmed && (
        <div role="alert" className="mt-2 text-xs text-err">
          Revoked, but not confirmed by a replica of the session store. If the
          store fails over, that session may work again until it expires.
        </div>
      )}
      <ConfirmModal
        open={ending !== null}
        title="End this session?"
        message={t(
          "{who} is signed out at once, with any open terminal or live view. They can sign in again.",
          { who: ending?.who ?? "" },
        )}
        confirmLabel="End session"
        danger
        busy={busy !== null}
        onConfirm={() => ending && void end(ending.ref)}
        onCancel={() => setEnding(null)}
      />
    </div>
  );
}
