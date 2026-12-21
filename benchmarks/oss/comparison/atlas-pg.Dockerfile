# Atlas from its official release image next to a throwaway PostgreSQL 17 dev database, so that
# `atlas migrate lint` runs in one container without a Docker socket.
FROM arigaio/atlas:1.4.0@sha256:f8f5be451e4b102b631c31848eeeeb475b7b807ebca00f3d040eafbf06cc864c AS atlas
FROM postgres:17.6-bookworm
COPY --from=atlas /atlas /usr/local/bin/atlas
