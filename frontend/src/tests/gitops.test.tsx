import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import GitOpsPage from "@/app/(shell)/gitops/page";
import { AddSourceModal } from "@/components/gitops/AddSourceModal";
import {
  addGitSource,
  removeGitSource,
  setGitOpsMode,
  syncArgoApplication,
  syncGitSource,
} from "@/lib/api/gitops";
import { button, click, fill, lastButton } from "./helpers";

let mode = "native";

vi.mock("@/components/editor/CreateResourceModal", () => ({
  CreateResourceModal: () => null,
}));
vi.mock("@/lib/api/gitops", () => ({
  addGitSource: vi.fn(),
  removeGitSource: vi.fn(),
  setGitOpsMode: vi.fn(),
  syncArgoApplication: vi.fn(),
  syncGitSource: vi.fn(),
}));
vi.mock("@/lib/hooks/useGitOps", () => ({
  useGitOps: () => ({
    data: {
      available: true,
      cluster: "c",
      mode,
      argoDetected: true,
      sources: [
        {
          id: "s1",
          name: "shop",
          repoURL: "https://example.com/r.git",
          intervalSeconds: 60,
          status: { phase: "Synced", objects: [] },
        },
      ],
    },
    mutate: vi.fn(async () => {}),
  }),
  useArgoApplications: () => ({
    data: {
      applications: [
        { namespace: "argocd", name: "web", repoURL: "r", syncing: false },
      ],
    },
    mutate: vi.fn(),
  }),
}));

beforeEach(() => {
  mode = "native";
  for (const f of [
    addGitSource,
    removeGitSource,
    setGitOpsMode,
    syncArgoApplication,
    syncGitSource,
  ])
    vi.mocked(f)
      .mockReset()
      .mockResolvedValue(undefined as never);
});

describe("GitOps", () => {
  // no confirmation today (docs/ui-actions.md): a mode or a sync takes one click
  it("changes nothing until a button is pressed", async () => {
    render(<GitOpsPage />);
    expect(setGitOpsMode).not.toHaveBeenCalled();
    expect(syncGitSource).not.toHaveBeenCalled();
    await click(button("Sync now"));
    expect(syncGitSource).toHaveBeenCalledExactlyOnceWith("s1");
    await click(button("Off"));
    expect(setGitOpsMode).toHaveBeenCalledExactlyOnceWith("off");
  });

  it("removes a source only when confirmed", async () => {
    render(<GitOpsPage />);
    await click(button("Remove"));
    await click(button("Cancel"));
    expect(removeGitSource).not.toHaveBeenCalled();
    await click(button("Remove"));
    await click(lastButton("Remove"));
    expect(removeGitSource).toHaveBeenCalledExactlyOnceWith("s1");
  });

  it("asks Argo CD to sync the chosen application only on its button", async () => {
    mode = "argocd";
    render(<GitOpsPage />);
    expect(syncArgoApplication).not.toHaveBeenCalled();
    await click(button("Sync now"));
    expect(syncArgoApplication).toHaveBeenCalledExactlyOnceWith(
      "argocd",
      "web",
    );
  });

  it("adds a source only with a token to apply as, and drops the tokens", async () => {
    render(<AddSourceModal onClose={() => {}} onAdded={() => {}} />);
    fill("Name", "shop");
    fill(/repository url/i, "https://example.com/r.git");
    const add = () => lastButton(/^(Add|Connect)/);
    expect(add().disabled).toBe(true);
    const secret = screen.getByLabelText(/service ?account token/i);
    fill(/service ?account token/i, "canary-apply-token");
    await click(add());
    expect(addGitSource).toHaveBeenCalledOnce();
    expect(vi.mocked(addGitSource).mock.calls[0][0]).toMatchObject({
      name: "shop",
      applyToken: "canary-apply-token",
    });
    expect((secret as HTMLInputElement).value).toBe("");
  });
});
