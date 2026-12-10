# Base images are pinned by digest (tag@sha256:...), so a build today and a build in a year start from the same bytes and a moved
# or poisoned tag cannot slip in. The tag stays for people; the digest is what Docker uses. Dependabot's `docker` ecosystem
# (.github/dependabot.yml) proposes digest bumps. To update by hand: `docker buildx imagetools inspect <image>:<tag>` and
# copy the top-level "Digest:" (the multi-arch index). The golang image must carry at least the Go version in backend/go.mod.
#
# Roadmap Phase 10's single combined image: one Go binary, the frontend's
# static export sitting next to it, no Node/npm in the final layer at all.
# See AGENTS.md's "Rendering model" — the Go backend serves that static
# export as-is (STATIC_DIR, see backend/static.go) from the same port as
# the API; it never runs Next.js or does any HTML templating itself.
#
# Local day-to-day development is unaffected: `npm run dev` and `go run .`
# still run separately with hot reload, exactly as before this file
# existed — this image is only built for a prod/test deploy.

# ---- frontend: `next build` (output: "export") -> frontend/out ----
FROM node:22-alpine@sha256:2dcba0c1231f6aeb65339ab6c76a46f4c1e5f697de5a48243abdcbf50edbc498 AS frontend
WORKDIR /app
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci
COPY frontend/ ./
# Same-origin in this image (the Go backend below serves both the API and
# this static export from one port) — relative API calls, no CORS needed.
ENV NEXT_PUBLIC_API_BASE=""
RUN npm run build

# ---- backend: static Go binary ----
FROM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS backend
WORKDIR /app
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
# -trimpath and an empty build id: the same source builds the same binary, whatever the build directory
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-buildid=" -o /vinaire .

# ---- final: no Node/npm, non-root, just the binary + static files ----
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
WORKDIR /app
COPY --from=backend /vinaire ./vinaire
COPY --from=frontend /app/out ./web

ENV STATIC_DIR=/app/web
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["./vinaire"]
