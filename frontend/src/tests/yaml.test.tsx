import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { CreateResourceModal } from "@/components/editor/CreateResourceModal";
import { YamlPanel } from "@/components/editor/YamlPanel";
import {
  createResource,
  dryRunResource,
  updateResource,
} from "@/lib/api/resources";
import { ApiError } from "@/lib/api/http";
import { button, click } from "./helpers";

// Monaco needs a real browser; a textarea stands for the editor.
vi.mock("@/components/editor/YamlEditor", () => ({
  YamlEditor: ({
    value,
    onChange,
  }: {
    value: string;
    onChange: (v: string) => void;
  }) => (
    <textarea
      aria-label="manifest"
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  ),
  YamlDiff: () => null,
}));
vi.mock("@/lib/api/resources", () => ({
  createResource: vi.fn(),
  dryRunResource: vi.fn(),
  updateResource: vi.fn(),
}));
vi.mock("@/lib/api/forms", () => ({
  useFormSchema: () => ({ data: undefined }),
}));

const dry = {
  apiVersion: "v1",
  kind: "ConfigMap",
  namespace: "app",
  name: "c",
  before: "a: 1",
  after: "a: 2",
  resourceVersion: "42",
};

beforeEach(() => {
  vi.mocked(dryRunResource).mockReset().mockResolvedValue(dry);
  vi.mocked(createResource)
    .mockReset()
    .mockResolvedValue(undefined as never);
  vi.mocked(updateResource)
    .mockReset()
    .mockResolvedValue(undefined as never);
});

const edit = (value: string) =>
  fireEvent.change(screen.getByLabelText("manifest"), { target: { value } });

describe("the YAML tab", () => {
  it("writes only after the reviewed dry run is confirmed, under its version", async () => {
    render(<YamlPanel yaml="a: 1" onApplied={() => {}} />);
    expect(button("Apply").disabled).toBe(true);
    edit("a: 2");
    await click(button("Apply"));
    expect(dryRunResource).toHaveBeenCalledExactlyOnceWith("a: 2", "update");
    expect(updateResource).not.toHaveBeenCalled();

    await click(button("Back to editor"));
    expect(updateResource).not.toHaveBeenCalled();

    await click(button("Apply"));
    await click(button("Confirm apply"));
    expect(updateResource).toHaveBeenCalledExactlyOnceWith("a: 2", "42");
    expect(createResource).not.toHaveBeenCalled();
  });

  it("writes nothing when the dry run is refused", async () => {
    vi.mocked(dryRunResource).mockRejectedValue(new Error("forbidden"));
    render(<YamlPanel yaml="a: 1" onApplied={() => {}} />);
    edit("a: 2");
    await click(button("Apply"));
    expect(screen.getByText(/forbidden/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Confirm apply" })).toBeNull();
    expect(updateResource).not.toHaveBeenCalled();
  });
});

describe("Create resource", () => {
  it("creates only after the dry run is confirmed", async () => {
    render(
      <CreateResourceModal
        templates={[{ label: "ConfigMap", yaml: "kind: ConfigMap" }]}
        onClose={() => {}}
        onCreated={() => {}}
      />,
    );
    await click(button("Review & create"));
    expect(dryRunResource).toHaveBeenCalledExactlyOnceWith(
      "kind: ConfigMap",
      "create",
    );
    expect(createResource).not.toHaveBeenCalled();
    await click(button("Create"));
    expect(createResource).toHaveBeenCalledExactlyOnceWith("kind: ConfigMap");
  });
});

// Fewer replicas in the YAML removes pods, and with whenScaled: Delete their
// volume claims: the edit is asked about like the Scale button (Phase 169).
describe("lowering a StatefulSet's replicas in the YAML", () => {
  const manifest = (replicas: number, whenScaled: string) =>
    [
      "spec:",
      `  replicas: ${replicas}`,
      "  persistentVolumeClaimRetentionPolicy:",
      `    whenScaled: ${whenScaled}`,
      "  volumeClaimTemplates:",
      "    - metadata:",
      "        name: data",
    ].join("\n");

  const review = async (before: string, after: string) => {
    vi.mocked(dryRunResource).mockResolvedValue({
      ...dry,
      apiVersion: "apps/v1",
      kind: "StatefulSet",
      name: "db",
      before,
      after,
    });
    render(<YamlPanel yaml={before} onApplied={() => {}} />);
    edit(after);
    await click(button("Apply"));
    await click(button("Confirm apply"));
  };

  it.each([
    ["the claims are already deleted on scaling", "Delete"],
    ["the same edit turns deletion on", "Retain"],
  ])("asks first when %s", async (_, whenScaledBefore) => {
    await review(manifest(3, whenScaledBefore), manifest(1, "Delete"));
    expect(updateResource).not.toHaveBeenCalled();
    expect(screen.getByText(/volume claims \(PVC\).*deleted/)).toBeTruthy();

    await click(button("Cancel"));
    expect(updateResource).not.toHaveBeenCalled();

    await click(button("Confirm apply"));
    expect(updateResource).not.toHaveBeenCalled();
    await click(button("Scale to 1"));
    expect(updateResource).toHaveBeenCalledExactlyOnceWith(
      manifest(1, "Delete"),
      "42",
      true,
    );
  });

  // What the dry run doesn't show (spec.ordinals.start), the server refuses.
  it("asks when the server refuses the write", async () => {
    vi.mocked(updateResource).mockRejectedValueOnce(
      new ApiError(409, "refused", {
        claimDeletion: {
          statefulSets: [{ namespace: "app", name: "db", replicas: 3 }],
        },
      }),
    );
    const moved = `${manifest(3, "Delete")}\n  ordinals:\n    start: 1`;
    await review(manifest(3, "Delete"), moved);
    expect(screen.getByText(/volume claims \(PVC\).*deleted/)).toBeTruthy();
    expect(updateResource).toHaveBeenCalledOnce();
    await click(button("Confirm apply"));
    expect(updateResource).toHaveBeenLastCalledWith(moved, "42", true);
  });

  it.each([
    ["the claims are kept", manifest(3, "Retain"), manifest(1, "Retain")],
    ["replicas grow", manifest(1, "Delete"), manifest(3, "Delete")],
    ["replicas stay", manifest(3, "Retain"), manifest(3, "Delete")],
  ])("applies straight away when %s", async (_, before, after) => {
    await review(before, after);
    expect(updateResource).toHaveBeenCalledOnce();
  });
});
