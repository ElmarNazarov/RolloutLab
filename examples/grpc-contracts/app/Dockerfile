# Example gRPC orders service (RL-FR-15). VERSION selects the wire layout: v1, v2, v2-compatible.
FROM golang:1.27.5-bookworm AS build
ARG VERSION=v1
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /orders .

FROM scratch
COPY --from=build /orders /orders
USER 65532:65532
EXPOSE 50051
ENTRYPOINT ["/orders"]
