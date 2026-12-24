import assert from "node:assert/strict";
import test from "node:test";
import { createResync } from "./streamResync.ts";

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

test("events that arrive during the fetch are put on top of it", async () => {
  const resync = createResync<string>();
  const answer = deferred<string[]>();
  let got: string[] = [];
  resync.record("before"); // no reload running: nothing to remember
  const run = resync.run(() => ({
    fetch: () => answer.promise,
    done: (fresh: string[], missed: string[]) => (got = [...fresh, ...missed]),
  }));
  resync.record("during");
  answer.resolve(["listed"]);
  await run;
  assert.deepEqual(got, ["listed", "during"]);
});

test("a second loss during a fetch means one more fetch, not two at once", async () => {
  const resync = createResync<string>();
  const first = deferred<number>();
  let fetches = 0;
  const results: number[] = [];
  const start = () => ({
    fetch: () => (++fetches === 1 ? first.promise : Promise.resolve(2)),
    done: (fresh: number) => results.push(fresh),
  });
  const run = resync.run(start);
  void resync.run(start);
  void resync.run(start);
  assert.equal(fetches, 1);
  first.resolve(1);
  await run;
  assert.deepEqual(results, [1, 2]);
});

test("a failed fetch leaves the page alone and the next loss fetches again", async () => {
  const resync = createResync<string>();
  let done = 0;
  await resync.run(() => ({
    fetch: () => Promise.reject(new Error("403")),
    done: () => done++,
  }));
  await resync.run(() => ({
    fetch: () => Promise.resolve(1),
    done: () => done++,
  }));
  assert.equal(done, 1);
});
