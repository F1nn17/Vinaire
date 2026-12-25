import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { RecipePanel } from "@/components/marketplace/RecipePanel";
import { revealSecretKey } from "@/lib/api/secrets";
import { createSecret } from "@/lib/values/secretHelpers";
import type { Recipe } from "@/lib/values/recipe";
import { button, click, fill } from "./helpers";

// The install questions: what they may do without being asked is nothing. A Secret is made or copied, and the
// values are changed, only on the button that says so.

vi.mock("@/lib/api/secrets", () => ({
  revealSecretKey: vi.fn(async () => "LIC-copied"),
}));
vi.mock("@/lib/values/secretHelpers", () => ({
  createSecret: vi.fn(async () => {}),
  copyCredentials: vi.fn(),
  findCredentialSources: vi.fn(async () => []),
  randomPassword: () => "generated-password",
}));
vi.mock("@/lib/api/allResources", () => ({
  getResourceObject: vi.fn(),
  useResourceTable: (kind: string | null) => ({
    data:
      kind === "core/v1/secrets"
        ? { rows: [{ namespace: "other", name: "license" }] }
        : { rows: [] },
  }),
}));
vi.mock("@/components/marketplace/FieldChecks", () => ({
  FieldChecks: () => null,
}));

const recipe: Recipe = {
  sections: [
    {
      id: "auth",
      title: "Administrator",
      options: [
        {
          id: "own",
          title: "My own Secret",
          default: true,
          fields: [
            {
              key: "secret",
              label: "Password Secret",
              required: true,
              generate: { passwordKey: "password" },
            },
            {
              key: "licence",
              label: "Licence Secret",
              default: "license",
              paste: { key: "key", prefix: "LIC-", hint: "starts with LIC-" },
            },
          ],
          set: [{ path: "existingSecret", value: "{secret}" }],
        },
      ],
    },
  ],
};

const onValues = vi.fn();
const panel = () =>
  render(
    <RecipePanel
      recipe={recipe}
      installNamespace="apps"
      release="web"
      values=""
      onValues={onValues}
    />,
  );

beforeEach(() => vi.clearAllMocks());

const nothingWritten = () => {
  expect(createSecret).not.toHaveBeenCalled();
  expect(revealSecretKey).not.toHaveBeenCalled();
};

describe("the install questions", () => {
  it("writes nothing on opening or typing", () => {
    panel();
    expect(button("Put into the values").disabled).toBe(true);
    fill(/Password Secret/, "my-secret");
    nothingWritten();
    expect(onValues).not.toHaveBeenCalled();
  });

  it("changes the values only on the button", async () => {
    panel();
    fill(/Password Secret/, "my-secret");
    await click(button("Put into the values"));
    expect(onValues).toHaveBeenCalledOnce();
    expect(onValues.mock.calls[0][0]).toContain("existingSecret: my-secret");
    nothingWritten();
  });

  it("creates a Secret with a password it never shows", async () => {
    const { container } = panel();
    await click(button("Create this Secret with a generated password"));
    expect(createSecret).toHaveBeenCalledExactlyOnceWith("apps", "web-admin", {
      password: "generated-password",
    });
    expect(container.innerHTML).not.toContain("generated-password");
  });

  it("refuses pasted text of the wrong shape, then stores the right one", async () => {
    panel();
    const box = screen.getByPlaceholderText("Paste the licence here");
    const { fireEvent } = await import("@testing-library/react");
    fireEvent.change(box, { target: { value: "nonsense" } });
    await click(button("Create the Secret from the pasted text"));
    expect(screen.getByText("starts with LIC-")).toBeTruthy();
    nothingWritten();
    fireEvent.change(box, { target: { value: " LIC-1 " } });
    await click(button("Create the Secret from the pasted text"));
    expect(createSecret).toHaveBeenCalledExactlyOnceWith("apps", "license", {
      key: "LIC-1",
    });
  });

  it("reads another namespace's Secret only when told to copy it", async () => {
    const { container } = panel();
    nothingWritten();
    await click(button("Copy other/license here"));
    expect(revealSecretKey).toHaveBeenCalledExactlyOnceWith(
      "other",
      "license",
      "key",
    );
    expect(createSecret).toHaveBeenCalledExactlyOnceWith("apps", "license", {
      key: "LIC-copied",
    });
    expect(container.innerHTML).not.toContain("LIC-copied");
  });
});
