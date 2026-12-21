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
ARG VERSION=0.1.0-dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/rolloutlab/rolloutlab/internal/boot.Version=${VERSION}" -o /out/rolloutlab ./cmd/rolloutlab \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rolloutlab-operator ./cmd/operator \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rolloutlab-labproxy ./cmd/labproxy

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home /var/lib/rolloutlab rolloutlab && mkdir -p /var/lib/rolloutlab && chown rolloutlab /var/lib/rolloutlab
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
