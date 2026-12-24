import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { SessionsList } from "@/app/(shell)/settings/SessionsList";
import { revokeSession } from "@/lib/api/keycloak";

const mutate = vi.fn(async () => {});
vi.mock("@/lib/api/keycloak", () => ({
  revokeSession: vi.fn(async () => {}),
  useSessions: () => ({
    data: {
      shared: false,
      sessions: [
        { ref: "mine", username: "me", current: true, expiresAt: 0 },
        { ref: "theirs", username: "other", current: false, expiresAt: 0 },
      ],
    },
    mutate,
  }),
}));

describe("ending a session", () => {
  it("ends the chosen one only, after a confirmation, never this one", async () => {
    render(<SessionsList />);
    const [mine, theirs] = screen.getAllByRole("button", {
      name: "End session",
    }) as HTMLButtonElement[];
    expect(mine.disabled).toBe(true);
    fireEvent.click(mine);
    expect(screen.queryByRole("dialog")).toBeNull();

    fireEvent.click(theirs);
    expect(screen.getByRole("dialog").textContent).toContain("other");
    expect(revokeSession).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(revokeSession).not.toHaveBeenCalled();

    fireEvent.click(theirs);
    const buttons = screen.getAllByRole("button", { name: "End session" });
    fireEvent.click(buttons.at(-1)!);
    await waitFor(() => expect(mutate).toHaveBeenCalled());
    expect(revokeSession).toHaveBeenCalledExactlyOnceWith("theirs");
  });
});
