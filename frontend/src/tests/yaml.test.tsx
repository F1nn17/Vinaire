import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { CreateResourceModal } from "@/components/editor/CreateResourceModal";
import { YamlPanel } from "@/components/editor/YamlPanel";
import {
  createResource,
  dryRunResource,
  updateResource,
} from "@/lib/api/resources";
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
