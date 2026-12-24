// What a page does when the live-update stream says it lost something ("resync"): fetch the list again and put the
// events that arrived meanwhile on top. Not SWR's own revalidation: every live update is a mutation, and SWR throws
// away a fetch that a mutation overtook, so on a busy cluster the reload would never land.

export type Reload<T, E> = {
  fetch: () => Promise<T>;
  done: (fresh: T, missed: E[]) => void;
};

export function createResync<E>() {
  let buffer: E[] | null = null; // events since the running fetch began
  let again = false;

  return {
    record(event: E) {
      buffer?.push(event);
    },
    // start is asked for each fetch, so that a reload repeated after a tab change fetches the tab now shown.
    async run<T>(start: () => Reload<T, E>): Promise<void> {
      if (buffer !== null) {
        again = true; // lost again while fetching: once more when this one is done
        return;
      }
      do {
        again = false;
        const events: E[] = [];
        buffer = events;
        const { fetch, done } = start();
        try {
          done(await fetch(), events);
        } catch {
          // the page keeps what it has; SWR's own revalidation (focus, reconnect) is still there
        }
      } while (again);
      buffer = null;
    },
  };
}
