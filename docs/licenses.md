# Dependency licences

**English** · [Русский](./licenses.ru.md)

`python3 scripts/license-report.py` reads the licence of every Go module the backend is built from and every production npm package of the frontend and **fails when one is
not permissive**. It runs in the `Security` workflow; `--write` regenerates [licenses-report.md](./licenses-report.md), the full list.

**Allowed:** MIT, Apache-2.0, BSD-2/3-Clause, ISC, MPL-2.0 (file-level copyleft; allowed because the libraries are linked unmodified), 0BSD, BlueOak-1.0.0, CC0-1.0, CC-BY-4.0, Unlicense, Zlib.
**Anything else** (GPL, AGPL, LGPL, an unreadable or missing licence) fails the check and is a decision of the owner, recorded here.

**One exception:** `@img/sharp-*` (LGPL-3.0 libvips binaries) are optional dependencies of Next.js's image optimiser. Vinaire is a static export that does not use `next/image`,
and only `frontend/out` goes into the image, so they are never shipped. Reviewed 2026-12-16.

Not verified: the Go licences are classified from the licence text by pattern (a module with an unusual text shows as UNKNOWN and fails rather than passes); this is an engineering check, not legal advice.
