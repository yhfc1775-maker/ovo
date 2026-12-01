# OVO 2.1.39 full audit, fixes and re-audit

## Scope and baseline

This audit uses `39aecd854e21ec476eae24ef3428804c04bcc319` (`2.1.39`) on branch `audit/20261201-full`. The 2.1.39 Release is published with 14 assets. The three supplied ledgers, verification report and PR #40 performance verification report were read before review.

## Fixes in this PR

- SQL user-list filtering/pagination, with escaped search literals and regression coverage.
- Batch relay entry resolution and request-level subscription endpoint snapshots, removing the remaining list N+1 path while preserving best-effort enrichment behavior.
- Month-end renewal arithmetic now clamps to target-month length from the original anchor; the frontend uses the same rule.
- Container agent install commands validate the 32-character lowercase hex secret and emit JSON-safe address values before writing `config.json`.
- Tunnel TLS certificates now have a background renewal sweep for ready certificates within 30 days, and node list rows expose an estimated remaining lifetime. The estimate is derived from the persisted issue timestamp and the fixed two-year issuance lifetime.
- The dashboard uses `createdTime` to distinguish same-hour buckets across dates; old responses retain the legacy label fallback.
- The frontend renders a clear no-default-subscription state, asks for confirmation before an actual username change during password update, validates latency target rows inline, and displays pending-delete final/retained counts.

## Regression result

The detailed checklist is in [regression-checklist.md](audit-evidence/20261201-full/regression-checklist.md). Focused tests for the 2.1.39 repairs, PERF-01..04 families, installer secret handling, realm offline errors, nft gates, renewal arithmetic and TLS renewal passed. No local P0/P1/P2 regression was found.

## Validation

Frontend build, 27 frontend tests, 18 static checks, small-text-weight gate, shell syntax and documentation consistency passed. Backend and both agent test modules were started with isolated temporary directories; their final logs are retained under `/home/adminuser/ovo-audit-tmp/` for handoff. No production host, 094, Lightsail or production database was accessed.

## Known items and limitations

- GitHub secret-scanning non-provider-pattern and validity-check settings remain disabled and have no usable API/UI control in this environment; the enabled core protections were verified.
- The supplied PR #40 large synthetic benchmark was not repeated; the supplied report is the evidence for the original 7.2M-row measurements.
- Native PostgreSQL, real protocol multi-user behavior (Hy2/TUIC/Naive/AnyTLS), reject-RST timing, and real-node certificate expiry/rotation were not run here.
- The live demo shell and deploy workflow were checked; Pages propagation and browser interaction were not treated as a substitute for Muse's real-machine acceptance.
- The exact cancelled-feature token `mux443` has zero source matches. Historical `port-mux` implementation names remain in the baseline's migration/compatibility and test inventory; this audit did not revive or extend that feature and records the inventory for Muse's separate removal decision.

## Delivery note

This checkout contains the audit branch and local commits only. It does not merge main, tag, release, or access production systems.
