# RolloutBench OSS harness image (RL-FR-11): pinned base images, static binary, non-root user.
# Build context: benchmarks/oss. APP is the scenario revision directory, e.g. umami-visit-id/app/old.
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY harness/harness.go harness/
ARG APP
COPY ${APP}/main.go app/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./app

FROM debian:12.12-slim
RUN useradd --uid 10001 --no-create-home --shell /usr/sbin/nologin app
COPY --from=build /out/api /usr/local/bin/api
USER 10001
EXPOSE 8000
CMD ["/usr/local/bin/api"]
