# OVO 2.1.39 full audit, fixes and re-audit

## Baseline and coverage

Reviewed baseline `39aecd854e21ec476eae24ef3428804c04bcc319` (`2.1.39`) on `audit/20261201-full`; the published release has 14 assets. The supplied 2.1.38 and 2.1.39 ledgers, hard-gate verification, and PR #40 performance report were read. Route census measured 195 `HandleFunc` registrations (204 API route entries) plus `/system-info`. Both agent module test suites and the frontend were exercised. Coverage details and command receipts are in `audit-evidence/20261201-full/`.

## Findings and changes

| ID / severity | Baseline location | Verification and outcome | Fix / evidence |
|---|---|---|---|
| PERF-02 / P1 | `go-backend/internal/http/handler/subscription.go:746`; `go-backend/internal/http/handler/kernel_relay.go:68` | Subscription list rendered endpoints using repeated node/kernel lookups; relay entries also resolved one forward at a time. | Added request-level endpoint snapshot and batch forward resolution. `ForwardEntriesBatch` equivalence and focused handler tests pass; commits `579cc7c`, `9b19c94`. |
| PERF-03 / P1 | `go-backend/internal/http/handler/handler.go:1041`; `go-backend/internal/store/repo/repository.go:1635` | User search and page slicing occurred after loading all users. | Added SQL-backed `ListUsersPage`, escaped wildcard search, and repository test; handler uses SQL paging. `go-backend/internal/store/repo` passes; commit `579cc7c`. Other reviewed list paths already had bounded pagination. |
| PERF-01 / P1 | `go-backend/internal/store/repo/repository.go` metric query helpers | The baseline already uses the latest-per-node metric query; no regression found. | Existing query and contract tests pass. The 7.2M-row benchmark was not repeated; supplied PR #40 report is retained in `performance.md`. |
| PERF-04 / P1 | `go-backend/internal/store/repo` incremental vacuum/reclaim helpers | Baseline uses page/time budgets. | Existing bounded-reclaim tests pass on isolated fixtures. No production database was accessed. |
| A-2 / P2 | `go-backend/internal/http/handler/mutations.go:2665` | Container agent config command interpolated an address into JSON without JSON escaping or format validation. | JSON-encodes special addresses; preserves the golden command for simple addresses. Added escaping and server-side secret-format validation test. Commits `9b19c94`, `04f9b0c`. |
| E-1 / P2 | `vite-frontend/src/pages/dashboard.tsx:84-100` | Hour-only labels merged buckets from different dates. | Bucket key now includes `createdTime` date and hour; old response fallback retained. Frontend build and checks pass; commit `579cc7c`. |
| E-2 / P2 | `vite-frontend/src/pages/change-password.tsx:42`; `vite-frontend/src/pages/profile.tsx:105` | Username was not prefilled and accidental username edits could be submitted without confirmation. | Prefills the current username and confirms an actual rename. Frontend build/checks pass; commit `579cc7c`. |
| E-3 / P2 | `vite-frontend/src/pages/tunnel.tsx:799,1545` | Pending-delete completion/retention counts were discarded. | Single and batch delete feedback now reports the returned counts. Frontend checks pass; commit `579cc7c`. |
| E-5 / P2 | `vite-frontend/src/pages/config/latency-card.tsx:54` | Latency target edits lacked row-level validation. | Added inline required/name/duplicate/address/port checks. Frontend build and static checks pass; commit `579cc7c`. |
| E-6 / P2 | `vite-frontend/src/pages/my-subscription.tsx:147,499` | Legacy area rendered an empty link box when no default subscription existed. | Shows an explanatory empty state and only renders links when a path exists. Frontend checks pass; commit `579cc7c`. |
| F-1 / P2 | `go-backend/internal/http/handler/jobs.go:14`; `handler.go:1102`; `go-backend/internal/config/tunnel_tls_ca.go:77,205` | No renewal sweep/visible expiry existed; CA loading rejected imminent expiry rather than renewing it. | Added a 30-day node-certificate renewal sweep, node-list remaining-life metadata, and CA renewal within 90 days with the same private key. The job refreshes its cached CA and reissues certificates for rows with an old CA fingerprint, including online nodes whose leaf certificates are still fresh. Config, repo and handler regression tests pass; commits `579cc7c`, `9b19c94`, `04f9b0c`, `b5f9b78`. Real-node distribution remains unverified. |
| F-2 / P2 | `go-backend/internal/store/repo/repository_mutations.go:2821`; `vite-frontend/src/pages/node/renewal.ts` | Repeated month increments drifted after short months instead of preserving the original renewal anchor. | Computes from the original day-of-month and clamps to each target month. Go regression tests and frontend build pass; commit `579cc7c`. |

The detailed 2.1.39 repair regression checklist is in `regression-checklist.md`. Local tests found no regression in the repaired P0/P1/P2 families. PERF-01 and PERF-04 were present on the baseline and did not require source changes.

## Other requested checks

- 2.1.39 repair checks: B1-2 rollback gate, D-1 uninstall identity/Swap ownership, C-1..C-5 nft/import/deletion/isolation/quota behavior, B1-1 zero flow limit, F-3 offline pause errors, R-1 ruleset/deploy checks, R-9 dependency versions, P2-1 BindIP isolation, and B-REALM-DEL typed offline errors were rechecked. Source tests and the supplied true-machine gate report passed where applicable.
- GitHub repository settings: main ruleset active, no bypass actor, 11 required status checks; secret scanning, push protection and Dependabot enabled. Non-provider patterns and validity checks are unavailable through the tested API/UI and remain disabled; no further enablement attempts were made.
- Manual source names OVO and 2.1.39. The demo returned the OVO shell and the deployment run for the baseline succeeded. Historical screenshots remain explicitly historical. This run did not complete the requested 15-by-60-second Pages propagation polling or browser-level step-by-step manual walkthrough.
- The exact cancelled-feature identifier scan returned zero before evidence was written. However, the baseline still contains an active 443/SNI port-multiplexing feature under names such as `node_port_mux`, `/node/port-mux/*`, and `KernelMuxApply` (31 files with named feature symbols, plus 3 files using its generic mux state). This conflicts with the cancellation requirement and is **unresolved** in this branch; it must not be treated as a completed audit or merged as-is.
- Command-contract test passes with zero panel/agent set difference. Its measured set is 39 names including 3 agent-side reject-only legacy commands, hence 36 sendable commands; this differs from the prompt's 35-item anchor and is recorded rather than altering the compatibility contract.
- The supplied PR #40 report confirms the original synthetic 7.2M-row benchmark. That full benchmark was not repeated here.

## Validation

Frontend build passed; `pnpm test` passed 27/27; `pnpm run check:all` passed 18/18; small-text gate, documentation consistency and shell syntax checks passed. Agent root and `go-gost/x` test suites passed. Backend full-module `go test ./... -timeout=30m` passed; handler took 882.915s and repository tests took 263.647s. The default full-module command without an explicit timeout expires in the long-running handler suite. Detailed command evidence is in `commands.txt`.

## Explicitly unverified

Native PostgreSQL migration/compatibility behavior, Hy2/TUIC/Naive/AnyTLS native multi-user operation, production reject-RST timing, and real-node certificate expiration/renewal were not run. They require an isolated PostgreSQL service, protocol-capable test nodes, and the 094/Lightsail machines. No production panel or database, 094, or Lightsail host was accessed by this audit run. The full-size PR #40 benchmark and the complete live manual/demo propagation checks also remain outstanding. A line-by-line disposition of every P3 row in all three ledgers and every legacy PR #31–38 repair was not completed; the checklist records the key release-critical regression families, not a false all-green assertion for those rows.

## Delivery status

This report documents an unresolved P1 cancellation mismatch (443/SNI multiplexing remains active) and outstanding requested verification. The branch is not ready for merge or release. No production systems, main branch, tag, or release were modified.
