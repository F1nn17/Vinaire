import { apiFetch } from "./http";

// Deleting a StatefulSet, a DaemonSet or a Job (the owner's decision of 2026-10-09: the
// multi-select in the Workloads lists works on every tab). Plain deletes as the caller; the
// backend removes the pods in the background, as `kubectl delete` does.
const del = (kind: string, namespace: string, name: string, body?: object) =>
  apiFetch(
    `/api/v1/${kind}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`,
    body
      ? {
          method: "DELETE",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        }
      : { method: "DELETE" },
  );

// A set with whenDeleted: Delete takes its volume claims with it: the backend
// refuses (claims.ts) until confirmClaimDeletion says the person agreed.
export async function deleteStatefulSet(
  namespace: string,
  name: string,
  confirmClaimDeletion?: boolean,
): Promise<void> {
  await del(
    "statefulsets",
    namespace,
    name,
    confirmClaimDeletion ? { confirmClaimDeletion } : undefined,
  );
}

export async function deleteDaemonSet(
  namespace: string,
  name: string,
): Promise<void> {
  await del("daemonsets", namespace, name);
}

export async function deleteJob(
  namespace: string,
  name: string,
): Promise<void> {
  await del("jobs", namespace, name);
}

// A Service or an Ingress (owner's decision of 2026-10-10: the Services & Ingress page has a
// multi-select and a Delete). Plain deletes as the caller.
export async function deleteService(
  namespace: string,
  name: string,
): Promise<void> {
  await del("services", namespace, name);
}

export async function deleteIngress(
  namespace: string,
  name: string,
): Promise<void> {
  await del("ingresses", namespace, name);
}
