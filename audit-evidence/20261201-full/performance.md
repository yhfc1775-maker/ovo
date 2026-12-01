# PR #40 performance cross-check

The supplied `VERIFY-REPORT-PR40.md` confirms PERF-01..04 as 4 P1 findings. The 2.1.39 baseline already contains the PERF-01 seek implementation and C-01 paging for node, forward, tunnel, inbound, kernel and subscription lists. This audit completed the remaining concrete gaps:

- user list search and page slicing now execute in SQL (`ListUsersPage`), including wildcard escaping;
- relay entry addresses are batch-resolved (`ForwardEntriesBatch`), and subscription rendering reuses a request-level relay/node/kernel snapshot;
- incremental vacuum remains bounded by a page and time budget; no real or production database was used;
- equivalent output tests and query-budget tests were run on isolated SQLite fixtures.

The original PR #40 full-size 7.2M-row benchmark was not rerun in this checkout; the supplied report is retained as the performance evidence baseline.
