# Pinned Rust toolchain for local development and CI parity.
FROM rust:1.100.1-bookworm
RUN rustup component add clippy rustfmt
