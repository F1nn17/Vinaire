import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import useSWR, { SWRConfig } from "swr";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { getWorkloads } from "@/lib/api/workloads";
import { useWorkloadsStream } from "@/lib/hooks/useWorkloadsStream";
import type { WorkloadRow } from "@/lib/types";

vi.mock("@/lib/api/workloads", () => ({
  getWorkloads: vi.fn(),
  getNodes: vi.fn(),
}));
vi.mock("@/lib/api/wsUrl", () => ({
  buildStreamURL: () => "ws://test/stream",
}));
vi.mock("@/lib/clusterStore", () => ({ useCurrentCluster: () => "home" }));

class FakeSocket {
  static last: FakeSocket | undefined;
  onmessage: ((m: { data: string }) => void) | null = null;
  constructor() {
    FakeSocket.last = this;
  }
  close() {}
  send(message: object) {
    this.onmessage?.({ data: JSON.stringify(message) });
  }
}

const row = (name: string) =>
  ({ name, namespace: "app" }) as unknown as WorkloadRow;

beforeEach(() => {
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.mocked(getWorkloads).mockReset();
});

// Roadmap Phase 144: the stream could not deliver something, so the list is fetched again, and what arrives while it
// is fetched is not undone by the older answer.
describe("a resync from the live-update stream", () => {
  it("fetches the list again and keeps what arrived meanwhile", async () => {
    let answer!: (rows: WorkloadRow[]) => void;
    vi.mocked(getWorkloads).mockReturnValue(
      new Promise<WorkloadRow[]>((resolve) => (answer = resolve)),
    );
    const cache = new Map();
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(SWRConfig, { value: { provider: () => cache } }, children);
    const { result } = renderHook(
      () => {
        useWorkloadsStream("pods", "");
        return useSWR<WorkloadRow[]>(["workloads", "pods", "", "home"], null)
          .data;
      },
      { wrapper },
    );
    await waitFor(() => expect(FakeSocket.last?.onmessage).toBeTruthy());

    act(() => FakeSocket.last!.send({ type: "resync" }));
    expect(getWorkloads).toHaveBeenCalledExactlyOnceWith("pods", "");
    act(() =>
      FakeSocket.last!.send({ type: "added", kind: "pods", row: row("late") }),
    );
    await act(async () => answer([row("listed")]));

    await waitFor(() =>
      expect(result.current?.map((r) => r.name)).toEqual(["listed", "late"]),
    );
  });
});
