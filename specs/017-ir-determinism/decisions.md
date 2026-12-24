# Decisions — 017 Deterministic IR contract order

- D1 (reversible): contracts are visited in sorted id order and per-version channels are sorted
  stably; no map iteration order reaches the IR.
- D2 (reversible): conflicting same-channel shapes from two approved contracts are an UNKNOWN on that
  service version instead of a deterministic pick: a silent pick would hide a contract error
  (RL-FR-10).
- D3 (reversible): the linearity test of the source scan compares run times for a file and a 4x larger
  file instead of a fixed time cap.
- No ADR or RFC applies; the conflict rule follows the existing RL-FR-10 handling of unknown facts.
