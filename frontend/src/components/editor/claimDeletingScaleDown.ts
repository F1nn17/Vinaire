import { parse } from "yaml";
import type { DryRunResult } from "@/lib/api/resources";

type Manifest = {
  spec?: {
    replicas?: number;
    volumeClaimTemplates?: unknown[];
    persistentVolumeClaimRetentionPolicy?: { whenScaled?: string };
  };
};

// The replica count a reviewed update would leave behind, when getting there
// deletes volume claims: a StatefulSet with claim templates, fewer replicas,
// and whenScaled: Delete once applied (the same change may be what sets it).
// Read from the dry run, i.e. from what the API server says it would store;
// null when nothing is deleted.
export function claimDeletingScaleDown(result: DryRunResult): number | null {
  if (result.kind !== "StatefulSet" || !result.apiVersion.startsWith("apps/"))
    return null;
  const before = (parse(result.before) as Manifest | null)?.spec;
  const after = (parse(result.after) as Manifest | null)?.spec;
  if (
    after?.persistentVolumeClaimRetentionPolicy?.whenScaled !== "Delete" ||
    !after.volumeClaimTemplates?.length
  )
    return null;
  // unset means 1
  const target = after.replicas ?? 1;
  return target < (before?.replicas ?? 1) ? target : null;
}
