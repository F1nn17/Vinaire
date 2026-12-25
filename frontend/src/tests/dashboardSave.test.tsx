import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { DashboardEditor } from "@/components/dashboards/DashboardEditor";
import { saveCustomDashboard } from "@/lib/dashboards/store";
import { button, click, fill } from "./helpers";

vi.mock("@/lib/dashboards/store", () => ({
  saveCustomDashboard: vi.fn(async () => {}),
}));
vi.mock("@/components/dashboards/PanelView", () => ({
  PanelView: () => null,
}));
vi.mock("swr", () => ({ default: () => ({}) }));

const onClose = vi.fn();
const onSaved = vi.fn();
const editor = () =>
  render(
    <DashboardEditor
      initial={{
        id: "mine",
        group: "Custom",
        title: "Mine",
        panels: [
          {
            title: "Up",
            kind: "line",
            unit: "short",
            queries: [{ expr: "up" }],
          },
        ],
      }}
      initialNamespace="team-a"
      isEdit
      onClose={onClose}
      onSaved={onSaved}
    />,
  );

beforeEach(() => vi.clearAllMocks());

describe("saving a dashboard", () => {
  it("writes nothing on opening or cancelling", async () => {
    editor();
    await click(button("Cancel"));
    expect(onClose).toHaveBeenCalledOnce();
    expect(saveCustomDashboard).not.toHaveBeenCalled();
  });

  it("cannot save one that is not complete", async () => {
    editor();
    fill("Dashboard title", "");
    expect(button("Save").disabled).toBe(true);
    await click(button("Save"));
    expect(saveCustomDashboard).not.toHaveBeenCalled();
  });

  it("saves once, in the namespace shown", async () => {
    editor();
    fill("Namespace to save in", "team-b");
    await click(button("Save"));
    expect(saveCustomDashboard).toHaveBeenCalledExactlyOnceWith(
      "team-b",
      expect.objectContaining({ id: "mine", title: "Mine" }),
    );
    expect(onSaved).toHaveBeenCalledExactlyOnceWith("mine");
  });

  it("stays open and says why when the cluster refuses", async () => {
    vi.mocked(saveCustomDashboard).mockRejectedValueOnce(
      new Error("forbidden by the cluster"),
    );
    editor();
    await click(button("Save"));
    expect(onSaved).not.toHaveBeenCalled();
    expect(screen.getByText(/forbidden by the cluster/)).toBeTruthy();
  });
});
