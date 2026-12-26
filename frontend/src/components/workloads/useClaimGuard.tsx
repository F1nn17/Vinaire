"use client";

import { useCallback, useState } from "react";
import { claimDeletionOf, type ClaimDeletion } from "@/lib/api/claims";
import { ClaimDeletionConfirm } from "./ClaimDeletionConfirm";

// Runs a change the server may refuse because it deletes volume claims: asks, and
// sends it again with a yes. False means the person said no and nothing was done;
// every other failure is thrown to the caller. The dialog goes into the caller's tree.
export function useClaimGuard() {
  const [ask, setAsk] = useState<{
    claims: ClaimDeletion;
    confirmLabel: string;
    answer: (yes: boolean) => void;
  } | null>(null);

  const guard = useCallback(
    async (
      confirmLabel: string,
      change: (confirm: boolean) => Promise<unknown>,
    ): Promise<boolean> => {
      try {
        await change(false);
        return true;
      } catch (err) {
        const claims = claimDeletionOf(err);
        if (!claims) throw err;
        const yes = await new Promise<boolean>((answer) =>
          setAsk({ claims, confirmLabel, answer }),
        );
        setAsk(null);
        if (!yes) return false;
        await change(true);
        return true;
      }
    },
    [],
  );

  const claimDialog = ask && (
    <ClaimDeletionConfirm
      claims={ask.claims}
      confirmLabel={ask.confirmLabel}
      onConfirm={() => ask.answer(true)}
      onCancel={() => ask.answer(false)}
    />
  );

  return { guard, claimDialog };
}
