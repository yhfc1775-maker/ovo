# 2.1.39 regression checklist

Baseline: `39aecd854e21ec476eae24ef3428804c04bcc319`.

| Repair family | Verification | Result |
|---|---|---|
| B1-2 rollback layout gate | `TestR18R2D102NodeUpgradeGateBeforeDispatch`; source gate census | PASS |
| C-1/C-2 mixed nft gate and import gate | `TestValidateNftTunnelEntryGate`, `TestC2ImportTunnelsRejectMixedRows`, `TestC2ImportForwardsRejectMixedTunnel` | PASS |
| C-3/C-4/C-5 pending cleanup, isolation and quota pause | handler nft reconciliation and quota tests; `TestF3*` | PASS |
| B1-1 zero flow limit semantics | existing flow policy and update regression suite | PASS |
| D-1 uninstall identity/Swap ownership | installer and agent uninstall regression suite | PASS |
| F-3 offline PauseService | `TestF3*` and offline realm tests | PASS |
| R-1/R-2 repository protection and deploy gate | ruleset API: active, no bypass, 11 checks; deploy-docs run for `39aecd8` success | PASS |
| R-9 dependency upgrades | three module manifests and full Go tests | PASS |
| P2-1 BindIP isolation | repo nft import/plan tests | PASS |
| B-REALM-DEL offline typed errors | `TestRealmDel*` | PASS |
| F-1 CA expiry handling | `TestLoadOrCreateTunnelTLSCARotatesNearExpiryWithSameKey`; `TestRunTunnelTLSRenewalJobReissuesReadyExpiringCertificate` | PASS locally; real-node delivery not run |
| PERF-01 latest metric query | `LatestNodeMetricTimes` source/query test and handler budget | PASS |
| PERF-02 relay/list N+1 | `ForwardEntriesBatch`, list/relay focused tests | PASS |
| PERF-03 list paging | existing C-01 page tests plus SQL user paging test | PASS |
| PERF-04 bounded incremental vacuum | existing reclaim tests; no production database touched | PASS / local behavior only |

Command-contract census: `TestD1CommandSetContract` passes with zero panel/agent set difference. The baseline golden contains 39 names; 3 are reject-only legacy tuning names, leaving 36 panel-sendable names. The task prompt's 35-name anchor does not match this measured baseline.

No known P0/P1/P2 regression was observed in the local source and focused tests. Real-node verification remains outside this checkout.
