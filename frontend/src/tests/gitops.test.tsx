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
import { ApiError } from "@/lib/api/http";
import { button, click, fill, lastButton } from "./helpers";

let mode = "native";

let status: object = { phase: "Synced", objects: [] };
let namespace = "apps";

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
          path: "k8s",
          recurse: true,
          namespace,
          status,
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
  status = { phase: "Synced", objects: [] };
  namespace = "apps";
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

  it("says how to read an error's full text only when it was withheld", () => {
    const { unmount } = render(<GitOpsPage />);
    expect(screen.queryByText(/dry-run=server/)).toBeNull();
    unmount();
    status = { phase: "Error", objects: [], detailsWithheld: true };
    render(<GitOpsPage />);
    expect(screen.getByText(/--dry-run=server .* -R -f k8s/)).toBeTruthy();
  });

  // Vinaire applies an object without a namespace into the source's one; kubectl
  // would take its own current namespace and miss the conflict (audit VNR-31)
  it.each([
    ["apps", "apps"],
    ["", "default"],
  ])("the suggested command names the namespace (%j)", (set, used) => {
    namespace = set;
    status = { phase: "Error", objects: [], detailsWithheld: true };
    render(<GitOpsPage />);
    expect(
      screen.getByText(
        new RegExp(`--field-manager=vinaire-gitops -n ${used} `),
      ),
    ).toBeTruthy();
    expect(screen.getByText(/without -n/)).toBeTruthy();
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

// Both "Sync now" buttons: a refusal for volume claims is asked about, and only
// a yes sends the sync again.
const refusal = (claimDeletion: object) =>
  new ApiError(409, "refused", { claimDeletion });

describe("a sync that deletes volume claims", () => {
  it("native: confirms the very commit that was shown", async () => {
    vi.mocked(syncGitSource).mockRejectedValueOnce(
      refusal({
        revision: "abc123",
        statefulSets: [{ namespace: "app", name: "db", replicas: 1 }],
      }),
    );
    render(<GitOpsPage />);
    await click(button("Sync now"));
    await click(button("Cancel"));
    expect(syncGitSource).toHaveBeenCalledExactlyOnceWith("s1");
    vi.mocked(syncGitSource).mockRejectedValueOnce(
      refusal({
        revision: "abc123",
        statefulSets: [{ namespace: "app", name: "db", replicas: 1 }],
      }),
    );
    await click(button("Sync now"));
    await click(button("Sync and delete the claims"));
    expect(syncGitSource).toHaveBeenLastCalledWith("s1", "abc123");
  });

  it("Argo CD: syncs again only after a yes", async () => {
    mode = "argocd";
    vi.mocked(syncArgoApplication).mockRejectedValueOnce(
      refusal({ statefulSets: [], unchecked: "other-cluster" }),
    );
    render(<GitOpsPage />);
    await click(button("Sync now"));
    expect(screen.getByText(/another cluster/)).toBeTruthy();
    expect(syncArgoApplication).toHaveBeenCalledExactlyOnceWith(
      "argocd",
      "web",
    );
    await click(button("Sync anyway"));
    expect(syncArgoApplication).toHaveBeenLastCalledWith("argocd", "web", true);
  });
});
