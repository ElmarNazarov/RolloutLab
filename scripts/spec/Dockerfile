# Spec gate image (SD-07, SD-12): Python 3.13 with git and the hash-pinned jsonschema of
# scripts/spec/requirements.txt, the same set CI installs. Build and run (see CONTRIBUTING.md):
#   docker build -t rl-spec:local -f scripts/spec/Dockerfile scripts/spec
#   docker run --rm -v "$PWD:/src" -w /src rl-spec:local python scripts/spec/check.py
# The internal specification is read from /src/.internal (or -e RL_INTERNAL_DIR=...) when present.
FROM python:3.13@sha256:c755b9da2bbf247d2ee0b9ea65436657f28b6e16fe086a8f5a3db99eea1d46de
COPY requirements.txt /tmp/spec-requirements.txt
RUN pip install --no-cache-dir --require-hashes -r /tmp/spec-requirements.txt \
    && rm /tmp/spec-requirements.txt \
    && git config --system --add safe.directory '*'
