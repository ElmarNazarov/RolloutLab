# RolloutLab control plane image: single `rolloutlab` binary (API, worker, MCP, CLI) + planner, and the
# lab delay proxy the worker builds its proxy image from (RL-FR-19, ADR 0007).
# Build: docker build -f deploy/docker/Dockerfile -t rolloutlab/rolloutlab:dev .
FROM rust:1.100.1-bookworm AS planner
WORKDIR /src
COPY Cargo.toml Cargo.lock ./
COPY crates ./crates
RUN cargo build --release --locked -p rolloutlab-planner

FROM golang:1.27.5-bookworm AS control
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY schemas ./schemas
COPY examples ./examples
ARG VERSION=0.1.1
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/rolloutlab/rolloutlab/internal/boot.Version=${VERSION}" -o /out/rolloutlab ./cmd/rolloutlab \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rolloutlab-operator ./cmd/operator \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rolloutlab-labproxy ./cmd/labproxy

# Runtime: distroless cc on Debian 13, debug variant, pinned by digest (RL-NFR-19): glibc, libgcc and
# libstdc++ for the planner, OpenSSL, CA certificates and tzdata, no package manager. The debug
# variant adds a static busybox (/busybox on PATH) because the documented flows run shell commands in
# the container (README quick start, install guide, kind drills: sh -c, stat, cat, cp, sed). The
# account database adds the rolloutlab user (uid 10001) the Helm chart and Compose files run as.
RUN mkdir -p /out/home \
 && printf '%s\n' 'root:x:0:0:root:/root:/sbin/nologin' 'nobody:x:65534:65534:nobody:/nonexistent:/sbin/nologin' \
      'nonroot:x:65532:65532:nonroot:/home/nonroot:/sbin/nologin' 'rolloutlab:x:10001:10001:rolloutlab:/var/lib/rolloutlab:/sbin/nologin' > /out/passwd \
 && printf '%s\n' 'root:x:0:' 'nobody:x:65534:' 'nonroot:x:65532:' 'rolloutlab:x:10001:' > /out/group

FROM gcr.io/distroless/cc-debian13:debug-nonroot@sha256:c366020d90478ea2a9deee4bc99aac7517a43728d717cf3b5e1c9b61a996b68f
COPY --from=control /out/passwd /out/group /etc/
COPY --from=control --chown=10001:10001 /out/home /var/lib/rolloutlab
COPY --from=planner /src/target/release/rolloutlab-planner /usr/local/bin/rolloutlab-planner
COPY --from=control /out/rolloutlab /out/rolloutlab-operator /out/rolloutlab-labproxy /usr/local/bin/
COPY examples /opt/rolloutlab/examples
ENV ROLLOUTLAB_HOME=/var/lib/rolloutlab ROLLOUTLAB_PLANNER=/usr/local/bin/rolloutlab-planner
USER 10001
VOLUME /var/lib/rolloutlab
EXPOSE 8480
# With a Docker socket, `serve` (in-process worker) expands the wildcard listen address to the
# container's non-lab interface addresses at start-up, so lab guests on the lab networks the worker
# joins cannot reach the API, /mcp or the webhook receiver (RL-FR-11, RL-NFR-12).
ENTRYPOINT ["/usr/local/bin/rolloutlab"]
CMD ["serve", "--listen", "0.0.0.0:8480", "--plaintext-behind-proxy"]
