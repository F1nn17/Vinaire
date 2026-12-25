import { render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import LoginPage from "@/app/login/page";
import { SessionsList } from "@/app/(shell)/settings/SessionsList";
import { UserMenu } from "@/components/layout/UserMenu";
import { loginWithToken, logout } from "@/lib/api/auth";
import { revokeSession } from "@/lib/api/keycloak";
import { reloadAtLogin } from "@/lib/hardRedirect";
import { button, click, fill, lastButton } from "./helpers";

const replace = vi.fn();
vi.mock("next/navigation", () => ({ useRouter: () => ({ replace }) }));
vi.mock("swr", () => ({
  default: () => ({ data: { mode: "token" } }),
}));
vi.mock("@/lib/api/auth", () => ({
  getAuthConfig: vi.fn(),
  loginWithToken: vi.fn(),
  logout: vi.fn(),
  oidcLoginURL: () => "/oidc",
}));
vi.mock("@/lib/hardRedirect", () => ({ reloadAtLogin: vi.fn() }));
vi.mock("@/lib/api/keycloak", () => ({
  revokeSession: vi.fn(),
  useWhoAmI: () => ({ data: { username: "alice" } }),
  useSessions: () => ({
    data: {
      shared: true,
      sessions: [
        { ref: "theirs", username: "other", current: false, expiresAt: 0 },
      ],
    },
    mutate: vi.fn(async () => {}),
  }),
}));

beforeEach(() => {
  vi.clearAllMocks();
  window.history.replaceState(null, "", "/login/");
});

describe("signing in", () => {
  it("sends the token only when asked, and says why it failed", async () => {
    vi.mocked(loginWithToken).mockRejectedValueOnce(new Error("no"));
    render(<LoginPage />);
    expect(button("Sign in").disabled).toBe(true);
    fill("Kubernetes ServiceAccount token", "  abc  ");
    expect(loginWithToken).not.toHaveBeenCalled();
    await click(button("Sign in"));
    expect(loginWithToken).toHaveBeenCalledExactlyOnceWith("abc");
    expect(screen.getByText("Login failed.")).toBeTruthy();
    expect(replace).not.toHaveBeenCalled();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("says when the sign-out that led here was not confirmed", () => {
    window.history.replaceState(null, "", "/login/?signout=unconfirmed");
    render(<LoginPage />);
    expect(screen.getByRole("alert").textContent).toContain(
      "no replica of the session store confirmed it",
    );
  });
});

describe("signing out", () => {
  async function signOut() {
    render(<UserMenu />);
    await click(button("User menu"));
    expect(logout).not.toHaveBeenCalled();
    await click(button("Sign out"));
  }

  it("tells the sign-in page when no replica confirmed it", async () => {
    vi.mocked(logout).mockResolvedValueOnce({ unconfirmed: true });
    await signOut();
    expect(reloadAtLogin).toHaveBeenCalledExactlyOnceWith("unconfirmed");
  });

  it("stays, and says so, when the server could not end the session", async () => {
    vi.mocked(logout).mockRejectedValueOnce(new Error("down"));
    await signOut();
    expect(reloadAtLogin).not.toHaveBeenCalled();
    expect(screen.getByText(/you are still signed in/)).toBeTruthy();
  });
});

describe("ending someone's session", () => {
  async function end(status: string) {
    vi.mocked(revokeSession).mockResolvedValueOnce({ status });
    render(<SessionsList />);
    await click(button("End session"));
    await click(lastButton("End session"));
    await waitFor(() => expect(revokeSession).toHaveBeenCalledOnce());
  }

  it("does not call an unconfirmed revoke done", async () => {
    await end("unconfirmed");
    expect(screen.getByRole("alert").textContent).toMatch(/replica/);
  });

  it("says nothing extra when it was confirmed", async () => {
    await end("revoked");
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
