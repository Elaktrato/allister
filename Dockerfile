# Every image is pinned by digest; the tag in front of the digest is only for
# humans (Docker pulls the digest). Base-image security updates therefore
# need scripts/update-pins.sh (see PINS.md), as do Tailwind upgrades.

# The css and build stages run on the build machine's platform (BUILDPLATFORM)
# for every target: the CSS is the same everywhere and Go cross-compiles, so
# a multi-architecture build (linux/amd64 and linux/arm64) needs no emulation.

# debian:bookworm-slim
FROM --platform=$BUILDPLATFORM debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e AS css
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# the Tailwind CLI runs here, so it is the build machine's architecture
ARG BUILDARCH
ARG TAILWIND_VERSION=v3.4.17
# sha256 of tailwindcss-linux-x64 and tailwindcss-linux-arm64 of TAILWIND_VERSION
ARG TAILWIND_SHA256_AMD64=7d24f7fa191d2193b78cd5f5a42a6093e14409521908529f42d80b11fde1f1d4
ARG TAILWIND_SHA256_ARM64=69b1378b8133192d7d2feb12a116fa12d035594f58db3eff215879e4ad8cf39b
RUN apt-get update && apt-get install -y --no-install-recommends curl ca-certificates && rm -rf /var/lib/apt/lists/*
RUN case "$BUILDARCH" in \
      amd64) ARCH=x64; SUM="${TAILWIND_SHA256_AMD64}" ;; \
      arm64) ARCH=arm64; SUM="${TAILWIND_SHA256_ARM64}" ;; \
      *) echo "unsupported BUILDARCH '$BUILDARCH' (amd64 or arm64)" >&2; exit 1 ;; \
    esac && \
    curl -fsSL -o /usr/local/bin/tailwindcss \
      "https://github.com/tailwindlabs/tailwindcss/releases/download/${TAILWIND_VERSION}/tailwindcss-linux-${ARCH}" && \
    echo "${SUM}  /usr/local/bin/tailwindcss" | sha256sum -c - && \
    chmod +x /usr/local/bin/tailwindcss
WORKDIR /src
COPY tailwind.config.js ./
COPY internal/appearance/tailwind-map.json ./internal/appearance/tailwind-map.json
COPY internal/web/templates ./internal/web/templates
COPY internal/web/static/input.css ./internal/web/static/input.css
RUN tailwindcss -c tailwind.config.js -i internal/web/static/input.css -o app.css --minify
# the built CSS maps colours to theme tokens and holds no fixed colour
COPY internal/appearance/css-smoke.sh ./internal/appearance/css-smoke.sh
RUN sh internal/appearance/css-smoke.sh app.css

# golang:1.27.4-bookworm (keep in step with go.mod's toolchain and scripts/go.sh)
FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34 AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
COPY --from=css /src/app.css internal/web/static/app.css
# Version information (GET /version, Settings > General); the release
# workflow passes the tag, the commit and the build time.
ARG VERSION=dev
ARG COMMIT=unknown
ARG DATE=unknown
ARG TARGETOS
ARG TARGETARCH
# The build also makes an empty /backups for the runtime image (distroless has
# no shell to mkdir).
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags="-s -w -X github.com/allister/allister/internal/version.Version=${VERSION} -X github.com/allister/allister/internal/version.Commit=${COMMIT} -X github.com/allister/allister/internal/version.Date=${DATE}" \
      -o /allister ./cmd/allister \
 && mkdir /backups

# The bare binary, for release assets: docker buildx build --target binary
# --output type=local,dest=dist (one directory per platform).
FROM scratch AS binary
COPY --from=build /allister /allister

# gcr.io/distroless/static-debian12:latest
FROM gcr.io/distroless/static-debian12:latest@sha256:d75cdd72874d4790092fcb1b058493ecf6bb5bf2b2b897045b00ff01d91843f2
COPY --from=build /allister /allister
# licences of the vendored fonts (OFL-1.1, Apache-2.0), see PINS.md
COPY LICENSES /licenses
# the empty backup folder (BACKUP_DIR, Settings > Backup)
COPY --from=build /backups /backups
ENV PORT=8080 DATA_DIR=/data
VOLUME /data /backups
EXPOSE 8080
ENTRYPOINT ["/allister"]
