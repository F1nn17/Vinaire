// Starts the Go backend for local development. The backend's own default is "same origin only"
// (no CORS_ALLOWED_ORIGINS); in development the UI runs on another port (next dev, :3100), so that
// origin is allowed here — and only here — unless the developer has set the variable themselves.
import { spawn } from "node:child_process";
import { fileURLToPath } from "node:url";
import path from "node:path";

const backend = path.join(path.dirname(fileURLToPath(import.meta.url)), "..", "backend");
const env = { ...process.env };
if (env.CORS_ALLOWED_ORIGINS === undefined) env.CORS_ALLOWED_ORIGINS = "http://localhost:3100";

const child = spawn("go", ["run", ...process.argv.slice(2), "."], { cwd: backend, env, stdio: "inherit" });
child.on("exit", (code, signal) => process.exit(code ?? (signal ? 1 : 0)));
for (const s of ["SIGINT", "SIGTERM"]) process.on(s, () => child.kill(s));
