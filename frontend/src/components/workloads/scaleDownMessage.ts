import { t } from "@/lib/i18n/translate";
import type { ScaleDownClaims } from "@/lib/types";

// What the person is asked before pods are removed (the arrows here, and the StatefulSet page's Scale
// button, and the YAML edit that lowers the replica count). A StatefulSet's volume claims stay, unless its
// persistentVolumeClaimRetentionPolicy.whenScaled is Delete.
export function scaleDownMessage(
  kind: "Deployment" | "StatefulSet",
  claims: ScaleDownClaims | undefined,
  name: string,
  target: number,
): string {
  if (kind === "Deployment")
    return t(
      "All pods of “{name}” will be stopped. The deployment stays: scale it up to start them again.",
      { name },
    );
  if (claims === "deleted")
    return t(
      "Pods of “{name}” will be removed, {n} will remain. The volume claims (PVC) of the removed pods will be deleted (retention policy whenScaled: Delete): their data is lost unless the volume itself is retained. Scaling up creates new, empty claims.",
      { name, n: target },
    );
  if (claims === "kept")
    return t(
      "All pods of “{name}” will be stopped. The StatefulSet and its volume claims (PVC) stay, with their data: scale it up to start them again.",
      { name },
    );
  return t(
    "All pods of “{name}” will be stopped. The StatefulSet stays: scale it up to start them again.",
    { name },
  );
}
