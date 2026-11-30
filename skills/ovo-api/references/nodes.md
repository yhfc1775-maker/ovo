# Node Management API

All node endpoints require admin privileges (role_id: 0).

## POST /api/v1/node/restart

Immediately restart the agent service (not the host). Request: `{"id":61}`.
The response `data` contains `id`, `success`, `status`, and `message`.
`status` is `dispatched`, `dispatch_unknown`, or `failed`; inspect it even
when the outer envelope has `code:0`. Dispatch waits at most 30 seconds.
The node list reports the durable reconnect verification in
`upgradeVerification`: a fresh connection must report its version within
two minutes. Acceptance alone does not prove that the agent restarted.

Ask for explicit operator confirmation before calling. An upgrade/rollback
already in flight blocks restart. Unsupported/manual installs fail with a
reason; the endpoint does not fall back to SSH or reboot the machine.

## POST /api/v1/node/batch-restart

Request: `{"ids":[61,21]}`. Select 1–50 distinct positive IDs and obtain
explicit confirmation. Only those IDs are dispatched, concurrently.
Response: `data.results` is an array with the same per-node result fields
as `/node/restart`; show each outcome and reason. Poll the node list for
reconnect verification. Do not automatically resend unknown/in-flight work.

These endpoints are separate from `/node/restart-schedule`, which persists
a systemd timer rather than requesting an immediate service restart.

## POST /api/v1/node/list

List all nodes with status information.

**Request:** `{}`

**Response:** `data` is a bare array of node objects (no wrapper). The
list DTO deliberately omits the node `secret`:

```json
{
  "code": 0,
  "data": [
    {
      "id": 1,
      "inx": 0,
      "name": "HK-Node-1",
      "remark": "",
      "expiryTime": null,
      "renewalCycle": "",
      "ip": "1.2.3.4",
      "serverIp": "1.2.3.4",
      "serverIpV4": "1.2.3.4",
      "serverIpV6": "2001:db8::1",
      "extraIPs": "",
      "port": "1000-65535",
      "interfaceName": "eth0",
      "http": 1,
      "tls": 1,
      "socks": 1,
      "tcpListenAddr": "[::]",
      "udpListenAddr": "[::]",
      "status": 1,
      "forwardMode": "agent",
      "version": "1.9.9",
      "expiryReminderDismissed": 0,
      "connLogEnabled": 0,
      "whitelistEnabled": 0,
      "whitelistExtra": "",
      "nftablesStatus": "",
      "nftablesError": "",
      "sshConfig": null
    }
  ]
}
```

The node-level connection log and whitelist fields are read-only in
the list response: `connLogEnabled` / `whitelistEnabled` are 1/0
(default 0 = off); `whitelistExtra` is the normalized IP/CIDR list
(comma-separated, `""` when unset); `nftablesStatus` is the agent's
reported nftables state — `""` = unknown / never attempted,
`installed` = installed, `auto_installed` = installed automatically
by the agent, `failed` = auto-install failed (the reason is in
`nftablesError`, `""` when there is no failure).

**Status Values:**
- `0` = Offline
- `1` = Online

## POST /api/v1/node/create

Create a new node.

**Request:**
```json
{
  "name": "US-Node-1",
  "serverIp": "5.6.7.8",
  "serverIpV4": "5.6.7.8",
  "serverIpV6": "2001:db8::2",
  "port": "1000-65535",
  "interfaceName": "eth0",
  "http": 1,
  "tls": 1,
  "socks": 1,
  "tcpListenAddr": "[::]",
  "udpListenAddr": "[::]",
}
```

**Fields:**

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| name | string | Yes | Node name |
| serverIp | string | Yes | Primary server IP (display) |
| serverIpV4 | string | No | IPv4 address |
| serverIpV6 | string | No | IPv6 address |
| extraIPs | string | No | Additional addresses |
| port | string | No | Allowed port range (default: "1000-65535") |
| interfaceName | string | No | Network interface for traffic |
| remark | string | No | Remark |
| expiryTime | number | No | Node expiry timestamp (ms) |
| renewalCycle | string | No | Renewal cycle label |
| http | number | No | Enable HTTP protocol (1/0) |
| tls | number | No | Enable TLS protocol (1/0) |
| socks | number | No | Enable SOCKS protocol (1/0) |
| tcpListenAddr | string | No | TCP listen address (default: "[::]") |
| udpListenAddr | string | No | UDP listen address (default: "[::]") |
| forwardMode | string | No | `"agent"` (default) or `"nftables"` |
| connLogEnabled | number | No | Node connection-log collection switch (1/0, bool also accepted; default 0 = off; the panel master switch `connlog_enabled` is the global gate) |
| whitelistEnabled | number | No | Node-level inbound whitelist switch (1/0, bool also accepted; default 0 = off; when on, the node list overrides the per-inbound whitelist settings of every inbound on the node) |
| whitelistExtra | string | No | Extra allow list for the node-level whitelist: IPs and CIDRs, comma-separated (e.g. `203.0.113.9, 10.0.0.0/8`); validated and normalized on write, invalid entries reject the whole request |

The panel generates the node secret itself at creation.

**Response:** success envelope with the new node's ID and its
one-time secret (shown only once — the panel stores only the secret
hash, so the plaintext cannot be retrieved again; reissue to rotate):
```json
{"code": 0, "msg": "操作成功", "data": {"id": 7, "secret": "0123456789abcdef0123456789abcdef"}}
```

## POST /api/v1/node/install

Generate installation command for a node.

**Request:**
```json
{"id": 2}
```

Optional fields: `channel` (release channel), `mode` (`"script"`
default, `"docker"` or `"docker-compose"`), `privileged` (container
modes only), `reissue` (`true` rotates the secret and returns the new
one once; omitted/`false` is view mode — command only, no rotation,
no secret).

**Response:** `data` is an object:
```json
{
  "code": 0,
  "data": {
    "command": "ok=0; ... VERSION=2.1.37 ./install.sh -a 'wss://panel.example.com:6365'",
    "secret": "",
    "rotated": false,
    "oneClickCommand": ""
  }
}
```
View mode returns `secret: ""`, `rotated: false` and no
`oneClickCommand`. With `reissue: true`, `secret` is the fresh secret
(shown only once) and `oneClickCommand` is the same command prefixed
with the secret as an environment variable
(`export OVO_NODE_SECRET='<secret>'; <command>; unset OVO_NODE_SECRET`),
ready to paste on the target server; the plain `command` never
contains the secret.

## POST /api/v1/node/update

Update node configuration.

**Request:** Same fields as create, with `id` field required. This
includes `connLogEnabled`, `whitelistEnabled` and `whitelistExtra`:
all three are optional and applied only when present in the request
(absent fields leave the stored value unchanged).

```json
{
  "id": 2,
  "name": "US-Node-1-Updated",
  "serverIp": "5.6.7.8",
  "http": 1,
  "tls": 1,
  "socks": 0
}
```

## POST /api/v1/node/delete

Delete a node.

**Request:**
```json
{"id": 2}
```

## POST /api/v1/node/delete-preview

Preview what deleting a node would affect (the tunnels it participates in) before actually deleting. Read-only, no side effects.

**Request:**
```json
{"ids": [2]}
```

## POST /api/v1/node/batch-delete

Delete multiple nodes.

**Request:**
```json
{"ids": [2, 3, 4]}
```

## POST /api/v1/node/batch-set-group

Set the display group of multiple nodes at once (display-only grouping on
the node page). An empty `group` moves the nodes out of their group. The
reserved name `未分组` is rejected for `group` (same rule as group create,
and as the `displayGroup` field of node create/update); an unregistered
group name is allowed and renders after the registered groups.

**Request:**
```json
{"ids": [2, 3, 4], "group": "Rack A"}
```

**Response:** `data` reports per-item results honestly:
```json
{
  "code": 0,
  "data": {
    "total": 3, "successCount": 2, "failCount": 1,
    "successIds": [2, 3],
    "failures": [{"id": 4, "reason": "节点不存在"}]
  }
}
```

## POST /api/v1/node/group/create

Create a node display group. The group is registered in the group order
list (`node_display_group_order`) and exists even while it has no member
nodes. Duplicate names (registered or in use) and the reserved name
`未分组` are rejected.

**Request:**
```json
{"name": "Rack A"}
```

**Response:** `data` is `{"name": "Rack A", "order": ["Rack A"]}`.

## POST /api/v1/node/group/rename

Rename a display group; member nodes' `displayGroup` values are updated
in cascade.

**Request:**
```json
{"oldName": "Rack A", "newName": "Rack B"}
```

**Response:** `data` is `{"updatedCount": 3, "order": ["Rack B"]}`.

## POST /api/v1/node/group/delete

Delete a display group; its member nodes fall back to ungrouped and the
name leaves the order list.

**Request:**
```json
{"name": "Rack B"}
```

**Response:** `data` is `{"updatedCount": 3, "order": []}`.

## POST /api/v1/node/check-status

Refresh and check status of all nodes.

**Request:** `{}`

**Response:** `data` is the full node list array (same shape as
`/api/v1/node/list`).

## POST /api/v1/node/update-order

Reorder nodes (for display purposes).

**Request:**
```json
{
  "nodes": [
    {"id": 1, "inx": 0},
    {"id": 2, "inx": 1}
  ]
}
```

## POST /api/v1/node/releases

List available OVO agent releases.

**Request:** `{}`

**Response:**
```json
{
  "code": 0,
  "data": [
    {"version": "1.9.9", "name": "1.9.9", "publishedAt": "2026-11-05T01:25:00+08:00", "prerelease": false, "channel": "stable"}
  ]
}
```

## POST /api/v1/node/upgrade

Upgrade a single node agent.

**Request:**
```json
{
  "id": 2,
  "version": "1.9.9"
}
```

## POST /api/v1/node/batch-upgrade

Upgrade multiple node agents.

**Request:**
```json
{
  "ids": [1, 2, 3],
  "version": "1.9.9"
}
```

## POST /api/v1/node/rollback

Rollback node agent to previous version.

**Request:**
```json
{"id": 2}
```

## POST /api/v1/node/rotate-secret

Rotate a node's authentication secret immediately. The old secret becomes
invalid, and the response returns the replacement once as
`data: {"secret":"...","rotated":true}` with a warning. Store it securely
and reinstall the agent with the new secret; it cannot be retrieved again.

**Request:** `{"id": 2}`

## POST /api/v1/node/upgrade-verification/clear

Clear a terminal upgrade or rollback verification record from the node list.
Only landed, failed, or superseded records can be cleared; an in-progress
`pending` verification is retained.

**Request:** `{"id": 2}`

## Example: Full Node Setup Workflow

```bash
# 1. Create node (response carries no data; read the ID back from the list)
curl -s -X POST "${OVO_BASE_URL}/api/v1/node/create" \
  -H "Authorization: ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{"name":"SG-Node-1","serverIp":"203.0.113.10"}'

NODE_ID=$(curl -s -X POST "${OVO_BASE_URL}/api/v1/node/list" \
  -H "Authorization: ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{}' | jq -r '.data[] | select(.name == "SG-Node-1") | .id')

# 2. Get install command (data is the command string)
curl -s -X POST "${OVO_BASE_URL}/api/v1/node/install" \
  -H "Authorization: ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d "{\"id\":${NODE_ID}}" | jq -r '.data'

# 3. Run install command on target server (manual step)

# 4. Verify node is online
curl -s -X POST "${OVO_BASE_URL}/api/v1/node/list" \
  -H "Authorization: ${TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{}' | jq ".data[] | select(.id == $NODE_ID) | {name, status}"
```

## POST /api/v1/node/dismiss-expiry-reminder

Dismiss the expiry reminder for a node (the dismissed state survives backup /
restore).

## POST /api/v1/node/latency/targets

Get / set latency test targets. A node may pick its own targets; empty means the
global default. Limits: at most 10 targets, names up to 20 chars, one call may
cover at most 200 nodes.

## POST /api/v1/node/latency/probe

Trigger an immediate latency probe for a node.

## POST /api/v1/node/latency/history

A node's latency trend to each reference point over a time window: bucketed
samples with per-point average / max / loss. Samples are retained for at most
7 days. Request: `{"id": 1, "hours": 24}` (`hours` optional, default 24, max
168). Response `data`: `{since, until, points: [{name, samples: [{t, ms,
lossPct}], avgMs, maxMs, lossPct}]}`; a bucket's `ms` is `null` when every
probe in that bucket failed.

## POST /api/v1/node/tune

Apply or revert the 6 sysctl tuning groups (BBR, buffers, TCP, …) on a node.
Applied values persist across reboots.

## POST /api/v1/node/restart-schedule

Set one node's scheduled agent restart (a fuse, off by default). Request:
`{"id": 1, "enabled": 1, "time": "04:00", "jitterMinutes": 30}` — `time` is
the node's local time in `HH:MM` (00:00–23:59); `jitterMinutes` is a random
delay window of 0–720 minutes after that time. The panel stores the setting
(authoritative) and pushes it to the agent, which persists it as a systemd
timer on the node: only the agent service (`ovo_agent`) restarts, never the
host, and the timer fires even while the panel is unreachable. Response
`data`: `{enabled, time, jitterMinutes, pushed}` — `pushed=false` means the
node was offline (the setting is stored and re-pushed automatically on
reconnect) or `pushError` explains the failure. nftables nodes have no
agent service and are rejected.

## POST /api/v1/node/swap-info

Read a node's live swap state (admin only). Request: `{"nodeId": 1}`.
Response `data`: `{totalMB, usedMB, entries, diskFreeMB, memTotalMB,
managedFilePresent, fileSizeMB}` — totals are host-wide; `entries` lists
every active swap on the host (`{name, type, sizeMB, usedMB}` from
`/proc/swaps`, including non-panel-managed partition/file swap, which is
reported but never touched); `managedFilePresent` tells whether a
panel-managed `/swapfile` exists, and `fileSizeMB` is that file's actual
on-disk size in MB (0 when absent, regardless of whether it is active) —
free space for a resize is judged as `diskFreeMB + fileSizeMB`. nftables nodes are rejected (no agent service).
Agent-side failures (node offline, timeout) come back with code `-2` and
the agent's message; an agent too old to know the command yields
`节点 agent 版本过旧，不支持一键设置 Swap，请先升级节点 Agent`.

## POST /api/v1/node/swap-set

Create or resize the node's panel-managed `/swapfile` (admin only).
Request: `{"nodeId": 1, "sizeGB": 2}` — `sizeGB` is an integer in 1–32,
validated by both the panel and the agent. Only `/swapfile` is managed;
any other existing swap is left untouched. The agent refuses when free
disk plus the existing `/swapfile` size is below the target plus a
256 MB reserve (the message carries the actual figures), and refuses to
swap off the current file when its used amount exceeds available memory
(MemAvailable), since swapoff would force the pages back into RAM.
On success the file is rebuilt, `/etc/fstab` is converged to exactly one
`/swapfile none swap sw 0 0` line (all other lines untouched), and
`data` returns `{before: {totalMB, usedMB}, after: {totalMB, usedMB},
sizeGB, warnings?}` — `warnings` holds non-fatal leftovers (e.g. the old
swap backup file could not be deleted). Failures restore the previous
file/state where possible, and the message names the failed step and the
actual current state; if the swap is already active but the fstab write
fails, the message says so explicitly (active now, but not persistent
across reboot, with the exact line to add by hand). nftables nodes and
containerized agents are rejected.

## POST /api/v1/node/route

Get the node's cached return-route classification (CN2 / 163 / 4837 / 9929 /
CMI / CMIN2 …). Results refresh every 24h; failures retry after 6h.

## POST /api/v1/node/route/probe

Trigger an immediate return-route probe (requires raw-socket permission on the
node: root or CAP_NET_RAW).

## POST /api/v1/node/nftables/test

Dry-run / test nftables rule application for a node's forwards.

## POST /api/v1/node/nftables/reconcile

Force reconciliation between desired forward rules and the node's actual
nftables state.

## POST /api/v1/node/nftables/clear

Clear the node's panel-managed nftables rules.

## POST /api/v1/node/nftables/pending-deletes

List forwards stuck in pending-delete (status=2) awaiting data-plane cleanup,
with retry count, next retry time and last error. Admin only. Deleting a forward
while its node is offline marks it pending-delete; a background job retries with
1m/5m/30m/2h backoff, capped at 24h.

## POST /api/v1/node/traffic/month

Each node's whole-machine NIC traffic since the 1st of this month, in the
viewer's time zone (the node list's “本月网卡” figure).

**Request:**
```json
{"tzOffset": 480}
```
`tzOffset` is the viewer's UTC offset in minutes (the frontend sends
`-new Date().getTimezoneOffset()`); values outside ±14h are treated as 0.

**Response:** `data` is a map of node ID to `[inBytes, outBytes]`:
```json
{
  "code": 0,
  "data": {"1": [1073741824, 2147483648], "2": [536870912, 1073741824]}
}
```

These are whole-machine NIC counters, a different metric from tunnel
billing / subscription quota counters — the two never reconcile and must
not be mixed.

## POST /api/v1/node/traffic/dropped

Each node's cumulative dead-lettered traffic bytes (traffic audit A-中-1):
bytes the agent quarantined after its spool batch went unconfirmed. This
traffic never entered any flow counter — it is lost traffic, not billed
traffic, and must not be mixed with tunnel billing / subscription quota
counters. Nodes without dead letters are absent from the map (implicitly 0).

**Request:** POST with an empty body.

**Response:** `data` is a map of node ID to dropped bytes:
```json
{
  "code": 0,
  "data": {"1": 5244335}
}
```

## GET /api/v1/node/connlog

Query one node's connection log (admin only): rows are client connections
observed at the entry machine — entry_node_id is the node the client
connected to, so this is "who connected to this server, on which port".
Query params: `nodeId` (required), optional `ip` (exact client-IP filter),
`offset`, `limit` (default 50, max 200). Rows are newest first and carry the
resolved `localPort` and `entryName` (direct inbound → its port and name;
forward entry → the forward entry's port and name; unresolvable → `localPort`
0 and the raw entry ID). Response data is a page object
`{rows, total, enabled, dropped, retentionDays}` — `total` is the row count
for this node under the same IP filter, `enabled` is the node's collection
switch state (it only gates collection; it never deletes history rows),
`dropped` is this node's cumulative collection drop count (the entry
machine's collector buffer overflowed; a non-zero value means the log may
be incomplete), `retentionDays` is the current retention period in days
(panel config `connlog_retention_days`, default 7).

## GET /api/v1/node/connlog-readiness

Readiness indicator for one node's connection log (admin only): tells
whether the agent is actually collecting, not just whether the switch is
on. Query param: `nodeId` (required). Response data:
`{nodeId, agentVersion, agentSupport, agentMinVersion, masterEnabled,
connLogEnabled, online, forwardMode, lastPush, lastRowAt, readiness,
reason, reasons}`.
`agentSupport` is `supported` (agent >= 2.1.5, the first version with the
U1 collection hook), `unsupported` (agent too old — no re-push will ever
produce rows), or `unknown` (version unparseable or missing, never
treated as supported). `connLogEnabled` is the node switch as int 0/1
(read with `=== 1`). `lastRowAt` is the newest row's start time in
milliseconds, or null when the node has no rows — a row within the last
24h is the only panel-side proof the agent is currently collecting.
`lastPush` is always `{status:"unknown", pushedAt:null, source:"none"}`
with a note: the panel does not persist runtime-config re-push results,
so the last push time is honestly unknown rather than invented.
`readiness` is `ready` (switch on and a row within 24h), `off` (master or
node switch off), `not_ready` (a definite blocker: nftables forward mode,
unsupported agent version, or offline), or `unknown` (cannot confirm
either way); `reason` is the primary reason, `reasons` lists all that
apply.

## POST /api/v1/node/connlog-repush

Force a synchronous re-push of one node's runtime config (admin only):
same redeploy funnel the connlog toggle uses, but explicit and with an
honest receipt. Body: `{nodeId}`. On success the response data is
`{nodeId, redeployed:true, tunnelCount, forwardCount}` (code 0); a kernel
re-push failure is reported as a `warning`, not a flipped success.
Failures return code -1 and are never silent: nftables-mode nodes are
rejected up front (no agent runtime config to push), offline nodes are
rejected (nothing was sent; the node re-pushes automatically on
reconnect), and a redeploy that the node does not confirm returns an
explicit failure message. Use this when readiness says `not_ready` or
`unknown` and the switch is on — it is the one-click fix for a stale
agent config (an agent upgrade or restart alone only reloads the agent's
local `gost.json` and does not fetch a fresh config).
