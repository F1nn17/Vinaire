import path from "node:path";
import { defineConfig } from "vitest/config";

// Component tests (Roadmap Phase 138): the screens whose buttons destroy or reveal something. The pure
// logic in src/lib stays on Node's own runner (npm run test:unit). JSX goes through the same runtime as
// the app's (lib/i18n/runtime), so a test sees what a person sees.
export default defineConfig({
  resolve: { alias: { "@": path.resolve(import.meta.dirname, "src") } },
  oxc: {
    jsx: { runtime: "automatic", importSource: "@/lib/i18n/runtime" },
  },
  test: {
    environment: "jsdom",
    include: ["src/tests/**/*.test.tsx"],
    setupFiles: ["src/tests/setup.ts"],
    restoreMocks: true,
    // Roadmap Phase 143: the coverage of the screens, a figure of its own next to the logic's (scripts/coverage.mjs screens).
    // Every screen is named, also one no test loads; off unless asked for (--coverage).
    coverage: {
      provider: "v8",
      include: ["src/app/**/*.tsx", "src/components/**/*.tsx"],
      reporter: ["lcovonly", "text-summary"],
      reportsDirectory: "coverage-screens",
    },
  },
});
