# Inbound Management API

Inbounds are the proxy endpoints rendered onto node kernels (Xray / sing-box).
All inbound endpoints require admin privileges unless noted. Inbound CRUD lives on
nodes: install a kernel first (see [kernels](kernels.md)), then create inbounds on it.

## POST /api/v1/inbound/list

List inbounds, optionally filtered by node / kernel.

## POST /api/v1/inbound/create

Create an inbound on a kernel. Protocol × kernel × transport combinations that the
kernel cannot render are rejected at creation time with a Chinese reason message
(see `/api/v1/kernel/capabilities` for the support matrix).

## POST /api/v1/inbound/update

Update an inbound (name, port, transport, security, settings, extra config).

> Note: 更新入站须回填凭据子字段，留空保留旧值；有意轮换走显式新值或 regenerate
> (`POST /api/v1/inbound/regenerate`). This covers the credential subfields
> (encryption secret, Reality private key / short IDs, listen address, UUID and
> password) and, when the stored inbound's protocol / security / transport
> matches, the Naïve username, the ShadowTLS password, the
> Shadowsocks method, the WebSocket transport path and the gRPC service
> name: leaving any of them empty on update keeps the stored value instead
> of rotating it. Creation is unchanged (empty values are generated).
>
> Partial-update caveat: VLESS ENC is a mode switch, not a credential
> refill — an update payload must resend `encryptionAuth` for an ENC
> inbound, because leaving it empty turns ENC off.
>
> Key-loss caveat: if a row's secrets cannot be decrypted with the current key,
> update requires re-entering the affected secret fields (the response names
> them, e.g. `settings.encryptionSecret`); leaving them empty is rejected
> instead of silently rotating them. Alternatively delete the bad row
> (`POST /api/v1/inbound/decrypt-failures` lists them).

## POST /api/v1/inbound/delete

Delete an inbound. An inbound selected as a default exit or split target must be
detached first.

> Note: a row whose server-side secrets cannot be decrypted with the current key
> (key lost / rotated) can still be deleted — the delete path reads the raw row
> and the receipt names the key problem instead of a generic error. Deleting the
> bad rows restores the inbound list, which otherwise stays fail-closed.

## POST /api/v1/inbound/decrypt-failures

List inbound rows whose server-side secrets cannot be decrypted with the current
key. Returns only non-secret fields (id, node id, name, protocol, port) so the
panel can offer per-row deletion while the inbound list itself stays fail-closed.
Delete each bad row via `POST /api/v1/inbound/delete`; the list recovers once all
bad rows are gone.

## POST /api/v1/inbound/batch-delete

Delete multiple inbounds in one call; each affected kernel receives one config push.

## POST /api/v1/inbound/batch-toggle

Enable / disable multiple inbounds in one call.

## POST /api/v1/inbound/toggle

Enable / disable a single inbound.

## POST /api/v1/inbound/probe

Probe inbound reachability from the panel.

## POST /api/v1/inbound/split

Read / save split-routing rules for an inbound (which traffic exits via which
outbound inbound). Rules pointing at deleted outbounds drop traffic instead of
falling back to direct.

## POST /api/v1/inbound/reset-traffic

Reset an inbound's traffic counters.

## POST /api/v1/inbound/regenerate

Regenerate an inbound's credentials (UUID / password / keys, including VLESS ENC
material). Existing share links for the inbound change accordingly.

## POST /api/v1/inbound/share

Get an inbound's share link / QR payload.

## POST /api/v1/inbound/import

Import external nodes: share links, Clash / sing-box / Surge configs, or a
subscription URL. Single import is capped at 500 nodes. Fetches go through the
panel's SSRF-protected fetcher (public https only, private-IP allowlist via
`OVO_FETCH_PRIVATE_ALLOWLIST`).

Import requires a panel-issued preview receipt. Call
`/api/v1/inbound/import/preview` with the exact same input, then pass its
`fingerprint` as `previewFingerprint` to this endpoint. The fingerprint is an
opaque receipt; a locally calculated content hash is not accepted. Requests
without a receipt or with changed content are rejected before any inbound is
written. The confirmation may also include `selected` identity keys and
`nameOverrides`.

## POST /api/v1/inbound/import/preview

Parse a share link, subscription text, uploaded file content, or subscription
URL without writing any inbounds. Returns `data.fingerprint`, parsed nodes
(`identityKey`, editable `name`, `protocol`, `address`, `port`, and safe
non-credential parameters), and per-entry parse errors. Confirm with the import
endpoint by sending the same `links`, `previewFingerprint`, selected identity
keys, and optional `nameOverrides`; changed subscription content is rejected
and must be previewed again.

## POST /api/v1/inbound/external/update

Update an imported (external) inbound, e.g. after re-importing its source.

## POST /api/v1/inbound/sub/info

Get subscription info for inbounds, including the default subscription token and
per-inbound subscription links. Login required.

## POST /api/v1/inbound/relay/list

List relay lines (tunnel forwards) attached to an inbound.

## POST /api/v1/inbound/relay/create

Attach a relay line to an inbound via a tunnel.

Multiple relay lines may attach the same tunnel to the same landing
target, as long as each uses a different entry port: the dedup gate
keys on (inbound, tunnel, landing target, entry port). Creating a
second line on the same entry port is rejected (the response names the
gate: "请勿重复创建") and creates nothing. Replaying the same request
with the same `Idempotency-Key` returns the first response unchanged
without creating a duplicate. Omitting `inPort` (auto port) skips the
gate and picks an unused port.

## POST /api/v1/inbound/relay/delete

Remove a relay line from an inbound.

## POST /api/v1/inbound/relay/probe

Measure relay lines now: `{"ids": [...]}` with relay line IDs, or all lines
when `ids` is empty / omitted. Entry nodes are probed first so the totals are
current. Response `data` is a map keyed by relay line ID (as a string); each
value carries the estimated per-point latency (`points`, same shape as node
latency points), the legs it is made of (`hops: [{from, to, ok, latencyMs,
lossPct, error}]`), the path total (`pathMs`) and the entry (`entry`,
`entryNodeId`).

## Outbound IP strategy (`outboundIpStrategy`)

Create / update payloads and inbound responses carry `outboundIpStrategy`,
which scopes the inbound's outbound connections: `auto` (default, dual-stack),
`ipv4_only`, `ipv6_only`, `prefer_ipv4`, `prefer_ipv6` (prefer falls back to
the other family after ~250 ms). Only Xray / sing-box kernels accept a
non-`auto` value (unknown values are rejected, never silently ignored);
sing-box must be ≥ 1.12 for any non-`auto` value, and Xray `prefer_*` needs
≥ 25.6.8. On update the field is optional: omit it to leave the strategy
unchanged.
