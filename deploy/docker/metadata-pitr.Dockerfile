# Team-profile metadata PostgreSQL with WAL archiving to the S3-compatible store (RL-NFR-11).
# Adds only the rolloutlab-walarchive helper (built from this repository) to the pinned PostgreSQL
# image; archive_command/restore_command call it (deploy/compose/compose.team.yaml).
# Build: docker build -f deploy/docker/metadata-pitr.Dockerfile -t rolloutlab/metadata-pitr:dev .
FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/rolloutlab-walarchive ./cmd/walarchive

FROM postgres:17.6-bookworm@sha256:f3bd19c606e442c3d7bdfa8002e03fe260a1023351e0ea4598032022b68dd6e3
# CA roots for https S3 endpoints (the Go binary reads the system bundle).
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/rolloutlab-walarchive /usr/local/bin/rolloutlab-walarchive
