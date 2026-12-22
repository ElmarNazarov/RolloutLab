# Reference image (RL-FR-11): pinned base images, static binary, non-root user.
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api .

FROM debian:12.12-slim
RUN useradd --uid 10001 --no-create-home --shell /usr/sbin/nologin app
COPY --from=build /out/api /usr/local/bin/api
USER 10001
EXPOSE 8000
CMD ["/usr/local/bin/api"]
