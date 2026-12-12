// How the audit viewer shows who did something (audit VNR-14). The name is what the identity provider sent — a person can often edit it and
// two people can share one — so the stable identity Vinaire records next to it (a hash of issuer + subject, or of the token) and the account
// the cluster saw are shown with it, and the viewer can filter on the stable one. Pure functions: no React, no alias imports.

export type WhoFields = {
  identity: string;
  subject?: string;
  kubernetesUser?: string;
};

// The second line under the name: the stable identity and, when there is one, the Kubernetes account. Empty for a record written before
// the fields existed.
export function whoDetails(e: WhoFields): string {
  const parts: string[] = [];
  if (e.subject) parts.push(e.subject);
  if (e.kubernetesUser) parts.push(`k8s: ${e.kubernetesUser}`);
  return parts.join(" · ");
}

// True when the name and the stable identity are the same text (a pasted token has no name: the record uses its hash as the name), so the
// viewer does not print it twice.
export function detailsRepeatName(e: WhoFields): boolean {
  return !!e.subject && e.identity === e.subject && !e.kubernetesUser;
}
