# Alembic runner image for lab migration steps (RL-FR-13). It carries Python, Alembic, SQLAlchemy and
# the PostgreSQL (psycopg2) and MySQL (PyMySQL) drivers only, and runs as nobody. The lab ships the
# revision script, a generated alembic.ini and a platform env.py to /work and invokes alembic with
# fixed argv; the image needs `sleep` and `tar` (present in the Debian base).
# Build, then declare the image in rolloutlab.yaml images and pin it with `rolloutlab release pin`:
#   docker build -t rolloutlab/alembic-runner:dev deploy/runners/alembic
FROM python:3.13-slim
RUN pip install --no-cache-dir alembic==1.16.5 SQLAlchemy==2.0.43 psycopg2-binary==2.9.10 PyMySQL==1.1.2 cryptography==46.0.1
USER 65534:65534
