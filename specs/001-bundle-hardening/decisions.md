# Decisions

- D1 (reversible): analysis hard cap default 64 MiB per file; tree cap default 256 MiB so one maximal file fits;
  both set server-side by `ROLLOUTLAB_MAX_SOURCE_FILE_BYTES` and `ROLLOUTLAB_MAX_SOURCE_TREE_BYTES`
  (boot configuration, never read from an imported project or bundle).
- D2: `releases.MaxFileBytes` (4 MiB) keeps one meaning: the limit for declared documents read by `ReadFile`.
  Source files use `SourceLimits`. The old "4 MiB means unknown" rule is removed.
- D3: limits are process-wide (`releases.SetSourceLimits`), like the plugin resolver, because `LoadDir` is called from
  the app, engine and CLI. Defaults apply when boot does not set them.
- D4: read of an analysed file is a single bounded pass (`io.LimitReader` to cap+1 plus hashing), so a file that
  grows during the read cannot exceed the cap.
- D6: release budget default 128 MiB (analysed bytes, distinct paths) bounds peak memory and the snapshot; with the
  64 MiB entry limit and 256 MiB bundle limit of the bundle format, a release within the defaults exports an importable bundle.
  Operators who raise the caps above the bundle limits get an explicit `RESOURCE_LIMIT` at export, never a bundle that import refuses.
- D5: the Windows gap is closed only by CI evidence; traceability keeps a gap line until the first green run is confirmed.
