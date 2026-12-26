// A change the backend refused because it would delete volume claims (Roadmap
// Phase 172): Helm upgrade and rollback, and both GitOps "Sync now". Nothing was
// written; the same request with confirmClaimDeletion goes through.
export type ClaimDeletion = {
  statefulSets: { namespace: string; name: string; replicas: number }[];
  // GitOps native: the commit the yes is for
  revision?: string;
  // Argo CD: why Vinaire could not look ("" or absent: it could)
  unchecked?: string;
};

export function claimDeletionOf(err: unknown): ClaimDeletion | null {
  const e = err as { status?: number; data?: { claimDeletion?: unknown } };
  const c = e?.data?.claimDeletion as ClaimDeletion | undefined;
  return e?.status === 409 && c && Array.isArray(c.statefulSets) ? c : null;
}
