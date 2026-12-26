import type { ClaimDeletion } from "@/lib/api/claims";
import { ConfirmModal } from "@/components/ui/ConfirmModal";
import { t } from "@/lib/i18n/translate";
import { scaleDownMessage } from "./scaleDownMessage";

// The question before a change that deletes volume claims is sent again with a
// yes: the Scale button's wording, once for each StatefulSet. For Argo CD it says
// "if", because Vinaire cannot see what Argo CD will apply.
export function claimDeletionMessage(
  claims: ClaimDeletion,
  tool: "vinaire" | "argocd",
): string {
  if (tool === "vinaire")
    return claims.statefulSets
      .map((s) =>
        s.removed
          ? t(
              "The StatefulSet “{name}” will be deleted, and its volume claims (PVC) with it (retention policy whenDeleted: Delete): their data is lost unless the volume itself is retained.",
              { name: s.name },
            )
          : scaleDownMessage("StatefulSet", "deleted", s.name, s.replicas),
      )
      .join(" ");
  if (claims.unchecked)
    return t(
      "Vinaire couldn't check what this sync does to StatefulSets ({reason}). If it lowers the replicas of one with persistentVolumeClaimRetentionPolicy.whenScaled: Delete, or deletes one with whenDeleted: Delete, volume claims (PVC) are deleted and their data is lost.",
      { reason: uncheckedReason(claims.unchecked) },
    );
  return t(
    "Argo CD decides what the sync applies, and Vinaire cannot see it beforehand. If the new version lowers the replicas of {names} with persistentVolumeClaimRetentionPolicy.whenScaled: Delete, or recreates one with whenDeleted: Delete, volume claims (PVC) are deleted and their data is lost.",
    {
      names: claims.statefulSets
        .map((s) => `${s.namespace}/${s.name}`)
        .join(", "),
    },
  );
}

function uncheckedReason(reason: string): string {
  if (reason === "other-cluster")
    return t("the application deploys to another cluster");
  if (reason === "not-compared")
    return t("Argo CD hasn't compared the application yet");
  if (reason === "too-many") return t("too many StatefulSets to look at");
  return t("they couldn't be read with your rights");
}

export function ClaimDeletionConfirm({
  claims,
  tool = "vinaire",
  confirmLabel,
  busy = false,
  onConfirm,
  onCancel,
}: {
  claims: ClaimDeletion | null;
  tool?: "vinaire" | "argocd";
  confirmLabel: string;
  busy?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  if (!claims) return null;
  return (
    <ConfirmModal
      open
      onTop
      title={t("Delete volume claims?")}
      message={claimDeletionMessage(claims, tool)}
      confirmLabel={confirmLabel}
      danger
      busy={busy}
      onConfirm={onConfirm}
      onCancel={onCancel}
    />
  );
}
