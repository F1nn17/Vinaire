"use client";

import { useEffect, useRef } from "react";
import { useSWRConfig } from "swr";
import { getWorkloads } from "@/lib/api/workloads";
import { buildStreamURL } from "@/lib/api/wsUrl";
import { useCurrentCluster } from "@/lib/clusterStore";
import { createResync } from "@/lib/streamResync";
import type { WorkloadKind, WorkloadRow } from "@/lib/types";

type StreamEvent = {
  type: "added" | "modified" | "deleted";
  kind: WorkloadKind;
  row: WorkloadRow;
};

// "resync": the server could not deliver something, so the list is fetched again (Roadmap Phase 144).
type StreamMessage = StreamEvent | { type: "resync" };

function rowKey(row: WorkloadRow): string {
  return `${row.namespace}/${row.name}`;
}

function applyEvent(rows: WorkloadRow[], event: StreamEvent): WorkloadRow[] {
  const eventKey = rowKey(event.row);

  if (event.type === "deleted") {
    return rows.filter((r) => rowKey(r) !== eventKey);
  }

  const exists = rows.some((r) => rowKey(r) === eventKey);
  if (exists) {
    return rows.map((r) => (rowKey(r) === eventKey ? event.row : r));
  }
  return [...rows, event.row];
}

// Opens a single WebSocket connection for the lifetime of the calling
// component and merges incoming add/modify/delete diffs into the matching
// useWorkloads(kind, namespace) SWR cache entry — no polling, no
// reconnect-on-filter-change. kind/namespace are read from refs inside the
// message handler so switching tabs or typing a namespace filter doesn't
// tear down and reopen the socket.
export function useWorkloadsStream(kind: WorkloadKind, namespace: string) {
  const { mutate } = useSWRConfig();
  const kindRef = useRef(kind);
  const namespaceRef = useRef(namespace);
  const cluster = useCurrentCluster();

  useEffect(() => {
    kindRef.current = kind;
    namespaceRef.current = namespace;
  }, [kind, namespace]);

  useEffect(() => {
    let ws: WebSocket | undefined;
    let cancelled = false;
    const resync = createResync<StreamEvent>();

    const reload = () =>
      resync.run(() => {
        const kind = kindRef.current;
        const namespace = namespaceRef.current;
        return {
          fetch: () => getWorkloads(kind, namespace),
          done: (fresh: WorkloadRow[], missed: StreamEvent[]) => {
            if (cancelled) return;
            const rows = missed
              .filter(
                (e) =>
                  e.kind === kind &&
                  (!namespace || e.row.namespace === namespace),
              )
              .reduce(applyEvent, fresh);
            mutate(["workloads", kind, namespace, cluster], rows, {
              revalidate: false,
            });
          },
        };
      });

    (async () => {
      const wsUrl = await buildStreamURL("/api/v1/stream/workloads");
      if (cancelled) return;
      ws = new WebSocket(wsUrl);

      ws.onmessage = (message) => {
        let event: StreamMessage;
        try {
          event = JSON.parse(message.data);
        } catch {
          return;
        }
        if (event.type === "resync") {
          void reload();
          return;
        }
        resync.record(event);

        const activeKind = kindRef.current;
        const activeNamespace = namespaceRef.current;
        if (event.kind !== activeKind) return;
        if (activeNamespace && event.row.namespace !== activeNamespace) return;

        const diff = event;
        mutate(
          ["workloads", activeKind, activeNamespace, cluster],
          (current: WorkloadRow[] | undefined) =>
            applyEvent(current ?? [], diff),
          { revalidate: false },
        );
      };
    })();

    return () => {
      cancelled = true;
      ws?.close();
    };
    // Reconnect when the selected cluster changes (a different cluster's
    // hub entirely) — kind/namespace are read live from refs above (kept
    // current by the effect above) rather than reconnecting on every
    // filter change.
  }, [mutate, cluster]);
}
