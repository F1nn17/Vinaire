import type { SearchResult } from "@/lib/types";
import { apiFetch } from "./http";

// What was found, and the kinds the backend did not get to in time.
export type SearchAnswer = { results: SearchResult[]; skipped: string[] };

// Real endpoint (Roadmap Phase 20).
export async function search(query: string): Promise<SearchAnswer> {
  let skipped: string[] = [];
  const results = await apiFetch<SearchResult[]>(
    `/api/v1/search?q=${encodeURIComponent(query)}`,
    undefined,
    (res) => {
      skipped = res.headers.get("X-Search-Skipped")?.split(",") ?? [];
    },
  );
  return { results, skipped };
}
