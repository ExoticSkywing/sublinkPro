# SublinkPro API Reference

Complete, verified endpoint catalog for the SublinkPro REST API. Base URL: `http://<host>:8000` (default port).

Every command below was cross-checked against the backend handlers (`api/*.go`, `routers/*.go`) **and** the live frontend calls (`webs/src/api/*.js`), which are the authoritative source for paths, methods, content types, and exact field names.

All routes under `/api/v1/...` require authentication via the `X-API-Key` header. The subscription-consume path `/c/` uses a share token instead (see Shares).

---

## How to Call (curl)

The primary, dependency-free way to call the API is **curl**, which ships on virtually every macOS, Windows 10+, and Linux system. (A Python convenience wrapper also exists — see "Optional helper script" below — but it is not required.)

Set these once per session:

```bash
export SUBLINK_BASE_URL=http://localhost:8000   # your instance address
export SUBLINK_API_KEY=prefix_xxx_yyy           # your API key
```

Four call patterns cover every endpoint:

```bash
# 1. GET (query params go in the URL)
curl -s -H "X-API-Key: $SUBLINK_API_KEY" \
  "$SUBLINK_BASE_URL/api/v1/nodes/get?page=1&pageSize=50"

# 2. POST form-encoded  (endpoints marked "form" below)
curl -s -H "X-API-Key: $SUBLINK_API_KEY" \
  --data-urlencode 'link=vless://...' \
  --data-urlencode 'group=US' \
  "$SUBLINK_BASE_URL/api/v1/nodes/add"

# 3. POST/PUT JSON  (endpoints marked "JSON" below)
curl -s -H "X-API-Key: $SUBLINK_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"name":"MyAirport","url":"https://...","cronExpr":"0 */6 * * *","enabled":true}' \
  "$SUBLINK_BASE_URL/api/v1/airports"

# 4. DELETE (often a query param)
curl -s -X DELETE -H "X-API-Key: $SUBLINK_API_KEY" \
  "$SUBLINK_BASE_URL/api/v1/nodes/delete?id=123"
```

**Critical — judge success by the body's `code`, not the HTTP status.** A failure commonly comes back as **HTTP 200 with `code:500`** in the body. Always parse the JSON and check `.code` (200 = success; 400/403/404/500 = failure, read `.msg`). For example: `... | python3 -c 'import sys,json;d=json.load(sys.stdin);sys.exit(0 if d.get("code")==200 else 1)'`, or just read the `code` field directly from the response.

For non-envelope responses (subscription output at `/c/`, SSE streams) there is no `{code,msg,data}` wrapper — read the raw body as-is.

Before calling, make sure `$SUBLINK_BASE_URL` and `$SUBLINK_API_KEY` are set; if not, guide the user to set them (see SKILL.md "Error Handling Playbook") rather than sending a broken request.

### Optional helper script

If Python 3 is available, `scripts/sublink.py` wraps the four patterns above (auth header, form-vs-JSON routing, and the `code` check with a non-zero exit on failure):

```bash
python scripts/sublink.py GET  /api/v1/nodes/get --query page=1
python scripts/sublink.py POST /api/v1/nodes/add --form link='vless://...' --form group='US'
python scripts/sublink.py POST /api/v1/airports --json name='MyAirport' --json enabled=true
```

It is a convenience only — everything it does can be done with curl. Use whichever is available.

---

## Response Envelope

All JSON endpoints return:
```json
{
  "code": 200,        // 200=success, 500=error, 400/403/404=client error
  "msg": "...",       // human-readable message
  "data": <any>,      // actual response data
  "i18nKey": "...",   // optional i18n key
  "i18nParams": {}     // optional i18n params
}
```
`code` lives in the body and is what matters — a failure can come back as HTTP 200 with `code:500`. Check `.code`, not the HTTP status.

## Content-Type Trap (read this — it's the #1 cause of "参数错误" failures)

Endpoints are NOT consistent. Sending the wrong body shape produces `参数错误` / validation errors. The rule, verified per-endpoint below:

- **Form-encoded** (`--form`): auth login, node add/update, subscription add/update, template add/update/delete. These read `c.PostForm(...)`.
- **JSON** (`--json`): access keys, **node batch operations**, **subscription preview**, subscription sort/batch-sort, chain rules, airports, tags, scripts, hosts, geoip, group-sort, node-check, settings, AI template endpoints. These use `c.ShouldBindJSON(...)`.
- **Query string** (`--query`): all GET lists/filters, plus several deletes and a few POSTs that take their args in the query (`copy`, `refresh`, `trigger`).

When a call fails with a parameter error, the most likely cause is form-vs-JSON mismatch or a wrong field name — re-check against the exact entry below before retrying.

Field-name casing is inconsistent across modules (e.g. node filters are lowerCamel query params, but subscription form fields and the preview JSON body are UpperCamel). Use the exact casing shown.

---

## Authentication & Access Keys

### Login (JWT) — usually not needed; prefer X-API-Key
**POST** `/api/v1/auth/login` — **form-encoded**
- Fields: `username`, `password`, `captchaKey`, `captchaCode`, `rememberMe`, optional `turnstileToken`
- Returns a JWT (14-day expiry) or an MFA challenge. Captcha is on by default, which is why headless login is impractical — use an API key instead.

### Get Captcha
**GET** `/api/v1/auth/captcha`

### Create API Key
**POST** `/api/v1/accesskey/add` — **JSON** (demo-restricted)
```json
{
  "username": "admin",                    // required — an existing username
  "expiredAt": "2025-12-31T23:59:59Z",    // optional, RFC3339
  "description": "AI skill"               // optional
}
```
Response data: `{"accessKey": "prefix_xxx_yyy"}` — **shown only once**.

### List API Keys
**GET** `/api/v1/accesskey/get/{userId}` (query: `?page=1&pageSize=20`)

### Delete API Key
**DELETE** `/api/v1/accesskey/delete/{accessKeyId}` (demo-restricted)

---

## Users

Base: `/api/v1/users`

- **GET** `/users/me` — current user info
- **POST** `/users/update` — **form** `username`, `password` (updates login credentials)
- **POST** `/users/change-password` — **JSON** (change password with old-password check)
- **POST** `/users/update-profile` — **JSON** (username / nickname)
- **GET** `/users/mfa` — TOTP status
- **POST** `/users/mfa/totp/begin` — **JSON**
- **POST** `/users/mfa/totp/confirm` — **JSON**
- **POST** `/users/mfa/totp/disable` — **JSON**
- **POST** `/users/mfa/recovery-codes/regenerate` — **JSON**

---

## Nodes

Base: `/api/v1/nodes`

### Add Node
**POST** `/nodes/add` — **form**
- **Required:** `link` (proxy URI, WireGuard config text, or Clash YAML containing `proxies:`)
- Optional: `name`, `nameMode` (`link` = use upstream name, `remark` = use custom `name`; `custom` is accepted as an alias of `remark`), `dialerProxyName`, `group`

### Update Node
**POST** `/nodes/update` — **form**
- Located by `oldlink` (and/or `oldname`), NOT by id.
- Fields: `oldname`, `oldlink`, `link` (required, the new/confirmed link), `name`, `nameMode`, `dialerProxyName`, `group`, `tags`

### Delete Node
**DELETE** `/nodes/delete` (query: `?id=123`)

### Batch Delete
**DELETE** `/nodes/batch-delete` — **JSON** `{"ids": [1,2,3]}`

### Batch Update Group / Dialer-Proxy / Source / Country (all JSON)
- **POST** `/nodes/batch-update-group` — `{"ids":[...], "group":"US"}`
- **POST** `/nodes/batch-update-dialer-proxy` — `{"ids":[...], "dialerProxyName":"..."}`
- **POST** `/nodes/batch-update-source` — `{"ids":[...], "source":"..."}`
- **POST** `/nodes/batch-update-country` — `{"ids":[...], "country":"US"}` manually assigns the same country code to selected nodes. Empty `country` clears the country marker.
- **POST** `/nodes/batch-fill-country` — **JSON** `{"airportId":123, "onlyEmpty":true}` fills node countries from enabled country rules by matching each node name. `airportId` is optional; when omitted, it scans all nodes. This is rule-based filling of empty/missing country values, not landing-IP detection. Use `/nodes/batch-update-country` when you already know the exact country code to set.

### List / Get Nodes
**GET** `/nodes/get` — query filters (all lowerCamel): `search`, `group`, `source`, `protocol`, `maxDelay`, `minSpeed`, `sortBy`, `sortOrder`, `page`, `pageSize`, array filters `countries[]`, `tags[]`. Returns `{items, total, page, pageSize, totalPages}` when paginated.

### Node Selector (compact picker list)
**GET** `/nodes/selector` — same query filters as `/nodes/get`; returns `{items:[{ID, Name, Group, Source, LinkCountry, ...}], total, ...}`. Use this to present nodes as a numbered pick list.

### Node Selector by IDs
**GET** `/nodes/selector/by-ids` (query: `?ids=1,2,3`)

### Get Node IDs (for "select all matching")
**GET** `/nodes/ids` — same filters as `/nodes/get`; returns the matching id array.

### Discovery lists (for building choices)
- **GET** `/nodes/groups` — all group names
- **GET** `/nodes/sources` — all sources
- **GET** `/nodes/countries` — all country codes present
- **GET** `/nodes/protocols` — all protocols in use
- **GET** `/nodes/group-stats` — per-group counts

### Other
- **GET** `/nodes/ip-info` (query: `?ip=1.2.3.4`)
- **GET** `/nodes/ip-cache/stats`
- **DELETE** `/nodes/ip-cache`
- **GET** `/nodes/protocol-ui-meta`
- **GET** `/nodes/parse-link` (query: `?link=vless://...`)
- **GET** `/nodes/raw-info` (query: `?id=123`)
- **POST** `/nodes/update-raw` — **JSON** `{"nodeId":123, "fields":{...}}` (demo-restricted)

---

## Subscriptions

Base: `/api/v1/subcription` (note the spelling — missing the second "s").

### Add Subscription
**POST** `/subcription/add` — **form**
- **Required:** `name` AND at least one of `nodeIds` (comma-separated node IDs), `groups` (comma-separated group names), or `airports` (comma-separated airport IDs).
- Output template: `config` = a template **filename** (the `file` value from `GET /template/get`, e.g. `clash.yaml`); empty = raw node list.
- Other optional form fields (UpperCamel unless noted): `airports` (comma-separated airport IDs), `scripts` (comma-separated script IDs), `IPWhitelist`, `IPBlacklist`, `DelayTime`, `MinSpeed`, `CountryWhitelist`, `CountryBlacklist`, `NodeNameRule`, `NodeNamePreprocess`, `NodeNameWhitelist`, `NodeNameBlacklist`, `TagWhitelist`, `TagBlacklist`, `ProtocolWhitelist`, `ProtocolBlacklist`, `DeduplicationRule`, `RefreshUsageOnRequest`, `UpdateInterval`, `MaxFraudScore`, `OnlyResidential`, `OnlyNative`, `ResidentialType`, `IPType`, `QualityStatus`, `UnlockProvider`, `UnlockStatus`, `UnlockKeyword`, `UnlockRules`, `UnlockRuleMode`.
- Name must be unique (duplicate → `订阅名称不能重复`).

### Update Subscription
**POST** `/subcription/update` — **form**, located by `oldname` (current name). Same field set as add, plus `oldname`.

### Get Subscriptions
**GET** `/subcription/get` (query: `?page=1&pageSize=20`). Paginated → `{items, total, ...}`; without paging → array. Each subscription includes ordered `Nodes`, `Groups`, `Airports`, and `Scripts` relation arrays when present.

### Delete Subscription
**DELETE** `/subcription/delete` (query: `?id=123`)

### Copy Subscription
**POST** `/subcription/copy` (query: `?id=123`)

### Sort Nodes
**POST** `/subcription/sort` — **JSON** `{"ID":123, "NodeSort":[{"ID":1,"Name":"...","Sort":0,"IsGroup":false,"IsAirport":false}, ...]}`. Airport sort items use the airport ID and `"IsAirport":true`; group sort items use `Name` and `"IsGroup":true`.

### Batch Sort
**POST** `/subcription/batch-sort` — **JSON** `{"ID":123, "sortBy":"delay", "sortOrder":"asc"}` (`sortBy`: source|name|protocol|delay|speed|country)

### Preview Nodes (which nodes survive the filters)
**POST** `/subcription/preview` — **JSON** (NOT form — UpperCamel field names):
```json
{
  "SubscriptionID": 123,            // either preview a saved sub by id...
  "NodeIDs": [1,2,3], "NodeSorts": [0,1,2],   // ...or preview an unsaved form
  "Groups": ["US"], "GroupSorts": [0],
  "AirportIDs": [10], "AirportSorts": [2],
  "Scripts": [1],
  "DelayTime": 300, "MinSpeed": 5,
  "CountryWhitelist": "", "CountryBlacklist": "",
  "TagWhitelist": "", "TagBlacklist": "",
  "ProtocolWhitelist": "", "ProtocolBlacklist": "",
  "NodeNameWhitelist": "", "NodeNameBlacklist": "",
  "MaxFraudScore": 0, "OnlyResidential": false, "OnlyNative": false,
  "ResidentialType": "", "IPType": "", "QualityStatus": "",
  "UnlockProvider": "", "UnlockStatus": "", "UnlockKeyword": "",
  "UnlockRules": "", "UnlockRuleMode": ""
}
```

### Metadata helpers
- **GET** `/subcription/protocol-meta`
- **GET** `/subcription/node-fields-meta`

### NodeNameRule variables
`NodeNameRule` is evaluated when subscription output names are rendered. Country-related variables are based on the node's stored country code:

- `$LinkCountry` — country code, such as `HK` or `US`; empty values render as `未知`.
- `$LinkCountryName` — country name looked up from Country Rules by `$LinkCountry`; falls back to the code when no matching country-rule name exists.
- `$Flag` — flag emoji generated from the country code.
- `$DuplicateIndex` — empty for the first duplicate-name occurrence, then `1`, `2`, `3`, and so on.

Other supported variables include `$Name`, `$LinkName`, `$Group`, `$Source`, `$Protocol`, `$Index`, `$Tags`, `$TagGroup(name)`, speed/delay variables, IP quality variables, and unlock variables such as `$Unlock` and `$Unlock(netflix)`.

### Chain Proxy Rules (all under a subscription id; bodies are JSON)
- **GET** `/subcription/{id}/chain-rules` — list
- **POST** `/subcription/{id}/chain-rules` — **JSON** create
- **PUT** `/subcription/{id}/chain-rules/sort` — **JSON** `{"ruleIds":[...]}` (must be defined before the `:ruleId` route)
- **PUT** `/subcription/{id}/chain-rules/{ruleId}` — **JSON** update
- **DELETE** `/subcription/{id}/chain-rules/{ruleId}`
- **PUT** `/subcription/{id}/chain-rules/{ruleId}/toggle`
- **GET** `/subcription/{id}/chain-options`
- **GET** `/subcription/{id}/chain-rules/preview`

---

## Shares

Base: `/api/v1/shares`

### Get Shares (for a subscription)
**GET** `/shares/get` (query: `?subId=123`) — `subId` is **required**. Optional paginated filters: `page`, `pageSize`, `keyword`, `ipFilter`, `sortBy`, `sortOrder`. `sortBy` accepts `access_count` or natural numeric-aware `name`; `sortOrder` accepts `asc` or `desc`.

### Add Share
**POST** `/shares/add` — **JSON**
```json
{
  "subscription_id": 123,                  // required
  "name": "Public Link",                   // optional
  "token": "",                             // optional, auto-generated if empty
  "expire_type": 0,                        // 0=never, 1=after N days, 2=specific datetime
  "expire_days": 30,                       // when expire_type=1
  "expire_at": "2025-12-31T23:59:59Z"      // when expire_type=2 (RFC3339)
}
```

### Update Share
**POST** `/shares/update` — **JSON** (same fields as add + `id` + `enabled`)

### Delete Share
**DELETE** `/shares/delete` (query: `?id=123`)

### Refresh Share Token
**POST** `/shares/refresh` (query: `?id=123`)

### Get Share Logs
**GET** `/shares/logs` (query: `?shareId=123`)

### Consume Subscription (the actual output a client fetches)
**GET** `/c/` (query: `?token=<shareToken>&client=<idx>`)
- Use `--raw` (this is NOT a JSON envelope — it's the rendered clash/v2ray/surge output).
- `token` is the **share token** (from `/shares/get` or `/shares/add`), NOT the API key.
- Client type auto-detected from User-Agent, or force with `client`.

---

## Templates

Base: `/api/v1/template`

### Get Templates
**GET** `/template/get` (query: `?page=1&pageSize=20`) — returns each template's `file`, `text`, `category` (clash|surge), `ruleSource`, etc. The `file` value is what a subscription's `config` field references.

### Add Template
**POST** `/template/add` — **form**: `filename`, `text`, `category`, `ruleSource`, `useProxy` (`true`/`false`), `proxyLink`, `enableIncludeAll` (`true`/`false`)

### Update Template
**POST** `/template/update` — **form**: `filename`, `oldname`, `text`, `category`, `ruleSource`, `useProxy`, `proxyLink`, `enableIncludeAll`

### Delete Template
**POST** `/template/delete` — **form**: `filename`

### Template Usage
**GET** `/template/usage` (query: `?filename=...`)

### ACL4SSR Presets
**GET** `/template/presets`

### Convert Rules
**POST** `/template/convert` — **JSON**

### AI Template Editing (edit sessions, all JSON; require the server's AI assistant to be configured in the web UI)

The current Template AI contract is an edit-session preview flow. The model must return structured operations, not a full replacement template. The server applies those operations to the current template, validates the candidate preview, then the client can accept the preview into the editor. Accepting does **not** save the template. Save through `/template/update` after the candidate is copied into the editor.

Short-lived session limits:

- Session TTL: `15m`
- Cleanup interval: `5m`
- Max active sessions per authenticated user: `10`
- Sessions are in memory only and are not persistent edit history

#### Start Edit Session Stream

**POST** `/api/v1/template/ai/edit-sessions/stream`, **SSE** (use `--raw`)

Request body:

```json
{
  "filename": "clash.yaml",
  "category": "clash",
  "currentText": "mixed-port: 7890\n...",
  "userPrompt": "Add a Hong Kong auto select policy group",
  "ruleSource": "",
  "useProxy": false,
  "proxyLink": "",
  "enableIncludeAll": false
}
```

SSE event names:

- `template.edit.session.created`
- `template.edit.model.delta`
- `template.edit.operations.ready`
- `template.edit.preview.validating`
- `template.edit.preview.ready`
- `template.edit.warning`
- `template.edit.error`
- `template.edit.completed`

Final preview payload fields include:

```json
{
  "sessionId": "unguessable-id",
  "status": "preview_ready",
  "baseHash": "sha256-or-revision-hash",
  "candidateHash": "sha256-or-revision-hash",
  "candidateText": "mixed-port: 7890\n...",
  "operations": [
    {
      "op": "insert",
      "anchor": "proxy-groups:\n",
      "position": "after",
      "newString": "  - name: HK Auto\n",
      "description": "Add Hong Kong auto group"
    }
  ],
  "validation": {
    "errors": [],
    "warnings": [],
    "detectedType": "clash",
    "protectedTokensFound": []
  },
  "warningFingerprint": "",
  "expiresAt": "2026-06-24T12:15:00Z"
}
```

`candidateText` here is the server-materialized preview after operations were applied and validated. It is not AI model output.

#### Get Edit Session

**GET** `/api/v1/template/ai/edit-sessions/:sessionId`

Returns the current session preview state, including `sessionId`, `status`, `filename`, `category`, `baseHash`, `candidateText` when available, `operations`, `validation`, `warningFingerprint`, `createdAt`, `expiresAt`, and `lastError`.

#### Accept Edit Session

**POST** `/api/v1/template/ai/edit-sessions/:sessionId/accept`, **JSON**

Request body:

```json
{
  "currentText": "mixed-port: 7890\n..."
}
```

`currentText` is optional, but clients should send the editor's current text when accepting a preview, especially after a previous accepted preview has not been saved yet. It is used only as editor base proof: when its revision hash matches the session `baseHash`, accept can proceed even if the template file on disk still contains an earlier saved version. It is not the candidate, is never persisted, and does not replace the server-built `candidateText` returned by accept.

If `currentText` is absent or doesn't match the session base, the server falls back to the saved template file freshness check. If the saved file changed since the session was created, accept fails with `AI_EDIT_STALE_BASE`. Validation errors still block acceptance. Validation warnings remain in the session payload as review metadata, but clients don't send warning-related request fields when accepting.

Response data:

```json
{
  "sessionId": "unguessable-id",
  "candidateText": "mixed-port: 7890\n...",
  "candidateHash": "sha256-or-revision-hash",
  "validation": {
    "errors": [],
    "warnings": []
  }
}
```

Accept verifies the owner, session expiry, `preview_ready` status, base hash freshness through either matching `currentText` or saved file content, and that validation has no errors. It returns the candidate text for the editor. It does not persist the template.

#### Discard Edit Session

**POST** `/api/v1/template/ai/edit-sessions/:sessionId/discard`

Marks the session discarded. It does not change the template or editor content.

#### Operation Schema

AI output must be an operation array. Supported v1 operations are exact-match only. `match` is optional and defaults to `unique` when omitted:

```json
[
  {
    "op": "replace",
    "oldString": "old exact text",
    "newString": "new text",
    "match": "unique",
    "description": "optional human summary"
  },
  {
    "op": "insert",
    "anchor": "exact anchor text",
    "position": "before",
    "newString": "inserted text",
    "description": "optional human summary"
  },
  {
    "op": "delete",
    "oldString": "exact text to remove",
    "match": "all",
    "description": "optional human summary"
  }
]
```

Rules:

- `replace` requires non-empty `oldString`, allows any `newString`, allows optional `match` of `unique` or `all` (empty is treated as the default unique mode), and forbids `anchor` and `position`.
- `insert` requires non-empty `anchor`, non-empty `newString`, and `position` of `before` or `after`, and forbids `oldString` and any explicit non-empty `match`. Anchors must stay exact and unique.
- `delete` requires non-empty `oldString`, allows optional `match` of `unique` or `all` (empty is treated as the default unique mode), and forbids `newString`, `anchor`, and `position`.
- In default `unique` mode, every target or anchor must match exactly once after line endings are normalized for matching.
- In explicit `all` mode, `replace` and `delete` apply to every exact occurrence of `oldString`; zero occurrences still fail with `PATCH_NO_MATCH`.
- `all` mode is intended only when the user clearly asks for all/every/全部/所有 exact occurrences. It does not enable fuzzy, regex, YAML-path, AST, or line-number matching.
- Operation application is atomic. If one operation fails, no preview is ready.

#### Error Codes

Common edit-session error codes:

- `AI_EDIT_INVALID_OPERATION`: operation type or fields are invalid
- `AI_EDIT_EMPTY_OPERATIONS`: model returned no operations
- `AI_EDIT_MALFORMED_OUTPUT`: model output was not valid contract JSON
- `AI_EDIT_LEGACY_OUTPUT`: model tried to return legacy full-template output
- `AI_EDIT_SESSION_LIMIT`: user has too many active sessions
- `AI_EDIT_SESSION_NOT_FOUND`: session id doesn't exist
- `AI_EDIT_SESSION_EXPIRED`: session expired, generate a new preview
- `AI_EDIT_STALE_BASE`: template base changed since the session was created, or the supplied `currentText` doesn't prove the editor still matches the session base while the saved file has also changed
- `AI_EDIT_VALIDATION_FAILED`: validation errors block acceptance
- `PATCH_NO_MATCH`: operation target or anchor was not found
- `PATCH_AMBIGUOUS_MATCH`: operation target or anchor matched more than once in default `unique` mode
- `PATCH_EMPTY_TARGET`: operation target was empty
- `PATCH_NOOP`: operation would not change content
- `PATCH_INVALID_INSERT_POSITION`: insert position was not `before` or `after`
- `PATCH_INVALID_MATCH_MODE`: operation used an unsupported `match` value or requested `match: "all"` for an insert at patch-application time

#### Breaking Change From Legacy Full-Template Generation

The old full-template AI endpoints are removed or return `AI_EDIT_LEGACY_REMOVED`:

- `POST /api/v1/template/ai/generate`
- `POST /api/v1/template/ai/generate-stream`
- `POST /api/v1/template/ai/validate`
- `POST /api/v1/template/ai/apply`

There is no supported fallback that accepts AI-generated full-template `candidateText` as the source of truth. Clients should use `/api/v1/template/ai/edit-sessions/*` and save accepted text through the normal template save flow.

> If `/api/v1/template/ai/edit-sessions/stream` returns an upstream or credential error, the server's AI assistant isn't configured, or its provider failed. The `/api/v1/settings/ai-assistant*` config endpoints reject API-key auth (login-session only), so this must be set up in the web UI.

---

## Subscription distribution (production fork)

Independent from legacy shares: stable recipient links use `/d/<64-hex-token>`.
Management base: `/api/v1/distribution`, existing administrator JWT or `X-API-Key` authentication. API keys retain existing administrator-level privileges; do not expose them in public pages or client applications.

Success envelope: `{"code":200,"data":...}`. Lists: `data.items` and `data.total`, query `page` (1-based), `size` (default 20, max 100). Credential/card search accepts `keyword` (full link/code or name/batch). Credentials, cards and requests accept `status`. Visits, requests and redemptions accept `credential_id`.

For recipient-link lookup use authenticated **POST `/credentials/search`** with JSON `{keyword, page?, size?, status?}`; do not put secret links in GET query strings or request-body logs. The trimmed keyword is limited to 2048 bytes without silent truncation. Full HTTP(S) `/d/<token>` links (including query/fragment) and complete 64-hex tokens match the indexed token hash exactly; name/batch text search remains available. Status filters and pagination are identical to GET; deleted links require `status=revoked` and omit the token. Lookup never activates or changes rights/cities. Rotated-out tokens are not retained and cannot locate the original record. URLs are parsed locally, never fetched; invalid/unmatched links produce an empty page.

| Method / suffix | Input / result |
| --- | --- |
| GET `/settings` | Full business settings (includes `free_subscription_id`, `paid_subscription_id`, `free_max_cap_days`, `free_renew_window_days`, `expose_expiry`, `integration_enabled`; never exposes `integration_secret`) |
| PUT `/settings` | Full settings object (read, edit, write); does not overwrite `integration_secret` |
| POST `/settings/integration-secret` | Generates/rotates the 64-hex HMAC integration secret (stored encrypted); returns plaintext once: `{"secret":"<64-hex>","integration_enabled":true}` |
| DELETE `/settings/integration-secret` | Disables the external HMAC integration endpoints by clearing the stored secret |
| GET `/credentials` | Paginated credentials including authorized export tokens, `free_draw_count`, `free_pity_count`, and allowed regions; default excludes `revoked`; `status=enabled|disabled|revoked` filters explicitly; revoked rows omit tokens |
| POST `/credentials/search` | Read-only credential search using JSON `{keyword, page?, size?, status?}`; full link/token exact match or name/batch search; returns the same page shape as GET |
| POST `/credentials` | `{name, batch?, count, subscription_id, plan?}`; `plan` accepts `""`/`"trial"` (default) or `"free"` (`trial_days: 0`; if `subscription_id` is 0 and `free_subscription_id > 0`, auto-uses the free pool); returns array with `id`, `token`, `status`, `plan`, `trial_days`, etc. |
| GET `/credentials/:id` | Credential and regions; revoked/deleted records remain available for read-only audit, without token |
| PATCH `/credentials/:id` | Optional `{name, subscription_id, status, rotate, permanent, expires_at}`; returns updated credential, token and regions; enabled/disabled/revoked; rotation invalidates old token; modifying `permanent`/`expires_at` on an unactivated link automatically sets `activated_at` |
| DELETE `/credentials/:id` | Permanently invalidate a link using the existing `revoked` state; preserve redemption history and paid-code ownership; safe to repeat |
| POST `/credentials/batch-delete` | `{ids: [1,2]}`; 1–100 unique positive IDs; atomic deletion, any missing ID rejects the batch |
| GET `/cards` | Paginated cards including export codes |
| POST `/cards/search` | Read-only card search using JSON `{keyword, page?, size?, status?}`; exact full-code or name/batch search; same page shape as GET |
| GET `/cards/:id` | Authenticated card details, including `deleted`; deleted cards are read-only audit records with `code` omitted |
| POST `/cards` | `{name, batch?, count, kind, days?, ends_at?}`; `kind` accepts `free`/`month`/`quarter`/`year`/`permanent`; for `kind="free"`, `days` accepts `0` (one-time blind-box card drawing 0–10d on redemption) or `1..10` (fixed-days one-time free card); non-free kinds require `days: 0`; returns card array with `code` |
| PATCH `/cards/:id` | Partial `{name?, kind?, ends_at?, enabled?}`; at least one known field; unused unbound one-time cards (`cycle == ""`) may change `kind` across `free`/`month`/`quarter`/`year`/`permanent` and edit `ends_at`; shared cycle cards (`cycle != ""`) and redeemed/bound cards lock `kind`/`ends_at`; `ends_at: null` clears deadline, omission preserves it |
| DELETE `/cards/:id` | Soft-delete/invalidate a code, preserving granted benefits and redemption history; repeating deletion is safe |
| POST `/cards/batch-delete` | `{ids: [1,2]}`; 1–100 unique positive IDs, atomic; missing ID rejects the batch |
| POST `/cards/free-cycle` | No body required; atomically obtains/creates the current shared free code |
| POST `/cards/free-cycle/reissue` | Explicit replacement of a deleted current-cycle code; no body; repeats return existing live/disabled record, never re-enable it |
| POST `/status` | `{link}`; sanitized recipient status, `plan`, regions, `region_limit`, `free_max_cap_days`, `free_renew_window_days`, recent denied candidates and request history |
| POST `/redeem` | `{link, code}`; returns original/new redemption record with `id`, `credential_id`, `card_id`, `kind`, `before`, `after`, `permanent`, `source`, `created_at`, `already_redeemed`, `granted_days`, `gacha_tier`, `gacha_shots`, `capped` |
| GET `/redemptions` | Paginated redemption history, adding `credential_name`, `credential_deleted`, `card_name`, `card_deleted`, plus `granted_days`, `gacha_tier`, `gacha_shots`, `capped`; no link tokens or codes |
| GET `/visits` | Paginated recent visits including IP, UA, city and decision |
| GET `/region-requests` | Paginated requests, with reason/contact/reply |
| POST `/region-requests` | `{link, visit_id, reason, contact?}`; visit must be this credential's CN city denial within 7 days |
| POST `/region-requests/:id/review` | `{approve, replace_region_id?, reply?}`; replacement required at the configured city limit; rejection requires reply |

Settings fields: `trial_days` (15), `free_days` (7), `cycle_days` (7), `cycle_anchor` (RFC3339 UTC, initial UTC day), `domain` (hostname only), `portal_url` (absolute HTTP(S), no query/fragment), `allowed_ua` (Go regexp), `fallback_subscription_id` (0 = notices only), `free_subscription_id` (0 = no auto-switch; auto-assigned on free-card redemptions and free-plan issuance), `paid_subscription_id` (0 = no auto-switch; auto-assigned on `month`/`quarter`/`year`/`permanent` redemptions), `free_max_cap_days` (1–30, default 10; 0 omits/preserves on legacy writes), `free_renew_window_days` (1–30, default 3; 0 omits/preserves on legacy writes), `expose_expiry` (bool, default `false`), `expired_message`, `expired_messages`. Read-only `integration_enabled` indicates whether an HMAC secret is configured. Days (`trial_days`/`free_days`/`cycle_days`) accept 1–365. Read defaults via GET; modifying cycle settings changes code boundaries. An empty domain uses the browser origin for exported links; managed-update links prefer configured domain, otherwise request host with HTTPS.

`region_limit` accepts 1 or 2 (default: 2). Use 1 for temporary city-limit testing; restore 2 afterwards. Omission/null/zero in older settings requests preserves the current value. Other values are invalid. Changes apply to both preflight and final delivery checks and region approvals. Lowering below an undeleted subscription's registered-city count rejects the entire write with `region_limit_conflict`, without deleting registrations. Startup migration sets legacy instances to 2 and preserves saved values on subsequent runs. This does not implement a physical-device limit.

For code lookup use authenticated POST `/cards/search`, keeping secrets out of query URLs and request-body logs. Trimmed keywords are limited to 2048 bytes; full codes match the indexed digest using redemption normalization: new 16-character codes accept either case, optional hyphens and ASCII whitespace; legacy 64-hex codes accept either case and surrounding whitespace. Exact code lookup never mixes fuzzy name matches or scans all ciphertexts. Partial codes do not search code contents. Non-code keywords retain name/batch text search. `status=enabled|disabled` and pagination remain effective, deleted cards are excluded, and searches never redeem or change cards/rights.

Credential deletion uses `revoked`, not a new database state. Legacy PATCH revocation remains supported and has the same deletion semantics; its response omits the token. Deleted rows cannot be restored, edited, rotated, renewed or redelivered by an original-batch retry (`conflict`). Audit references, activation, cities, expiry and paid-card ownership remain intact; historical paid cards never become available to another recipient. Normal `disabled` links can still be re-enabled. All deletion endpoints require administrator JWT/API-key authentication. Client visit results distinguish `inactive` (disabled) from `revoked` (permanently deleted). Built-in denial reasons, recovery actions and portal URLs render as separate unusable notice nodes; disabled/deleted responses never inherit expiry fallback resources.

The default `allowed_ua` includes the explicit `FlClash`, `Bettbox`, and `ClashMetaForAndroid` client identifiers with the existing name-boundary check. Such requests select Clash YAML without a `client` query override. Startup upgrades only the exact previous default regexp; custom allowlists remain authoritative and are not replaced. This compatibility entry does not bypass IP/city/expiry/status checks. A rejected UA still returns HTTP 403 with `Unsupported subscription client` and records `ua_denied` for a valid link.

`expired_messages` is an optional ordered array of 1–10 nonempty single-line strings (maximum 200 Unicode characters each after trimming; control characters are rejected). Example: `"expired_messages": ["Subscription expired", "Redeem a code to renew", "{portal}"]`. Each item produces one unusable notice node; `{portal}` expands to the complete public portal URL. No URL is implicitly appended to configured items. Duplicate expanded names get numeric suffixes. The array takes precedence over legacy `expired_message`; GET returns `null` for legacy settings, which render the legacy message and portal as two separate nodes. Omitting the array or sending `null` preserves any saved list; an empty array is invalid. New callers supplying the array may omit `expired_message`; old callers must still supply that field (1–200 bytes). Saving notices changes only expired responses, not other denials or the selected fallback policy. Clients see changes on their next refresh.

Credential `subscription_id` updates require an existing, non-deleted resource subscription with a positive ID. Omission leaves the resource unchanged. Switching is allowed before/after activation but not after revocation; it preserves the token, activation, rights, expiry and cities unless those other fields are explicitly patched. The next client refresh uses the replacement resources. A resource switch before final delivery authorization discards the already-rendered old response with HTTP 503 and does not activate or register a city. Successful and notice responses use the credential name as their filename and `profile-title` (`base64:` UTF-8); clients may retain their previously imported local name.

All timestamps accept RFC3339; optional deadlines may be null. Batch count is 1–100. For counts above one, credential/card names append a three-digit suffix (`name-001`, `name-002`, …); single-item names stay unchanged. Existing names are not migrated. Repeating an explicit batch returns original items; conflicting count/resource/kind returns `conflict`. Keep each batch ID unique to one delivery operation. Redeeming a card on an unactivated credential automatically sets `activated_at`. One-time cards (paid cards and one-time free blind-box/fixed cards with `cycle == ""`) bind to one credential forever (`benefit_key = card:<id>`); duplicate redemption returns the original record without extension. Shared cycle free codes (`cycle != ""`) are reusable by different credentials once per credential per UTC cycle. Free cards require either unactivated/expired status or `≤ free_renew_window_days` remaining (else `free_window_not_open` without burning the code), never shorten active trial/paid/permanent rights (`already_covered`), and cap accumulation at `now + free_max_cap_days` (`capped: true` when truncated). For `kind="free"` with `days=0`, the server draws `0–10` days using `crypto/rand` with star tiers (`0d→1★`, `1–3d→2★`, `4–6d→3★`, `7–9d→4★`, `10d→5★`), 3-shot `gacha_shots` breakdown, first-draw boost (`free_draw_count == 0`: `4d 30%, 5d 30%, 6d 20%, 7d 10%, 8d 3%, 9d 2%, 10d 5%`), 7-draw hard pity (`free_pity_count >= 7`: `7d 45%, 8d 25%, 9d 20%, 10d 10%`), 0-day unlucky shield (`4d 28%, 5d 27%, 6d 19%, 7d 10%, 8d 6%, 9d 5%, 10d 5%`), and standard pool (`0d 5% | 1d 6%, 2d 11%, 3d 15% | 4d 18%, 5d 17%, 6d 12% | 7d 6%, 8d 4%, 9d 3% | 10d 3%`). Paid cards (`month` +1m, `quarter` +3m, `year` +12m, `permanent`) extend from `max(now, expires_at)` and switch `subscription_id` to `paid_subscription_id` if configured; free cards switch to `free_subscription_id` if configured. Current free code generation is on demand, not a background schedule; call the endpoint from automation each cycle. A disabled current code remains disabled.

Both redemption APIs retain HTTP 200 for safe idempotent retries. `already_redeemed: false` means this request granted benefits; `true` means it returned the original redemption with no additional renewal. This response-only flag is not stored. Display original `created_at` for duplicate feedback; do not treat historical `after` as the current subscription expiry, since administrators or subsequent redemptions may have changed it. Query `/status` for current state. History names are current names (not snapshots); deleted-card names remain available, and missing related rows produce empty names for an ID-label fallback. Neither history nor deleted-card details exposes secret/code/token fields. Live card details keep the same authorized export-code access as the card list.

Newly issued card `code` values use 16 random letters/digits (80 bits) grouped `XXXX-XXXX-XXXX-XXXX`. Both redemption APIs accept either case, optional hyphens and ASCII whitespace. Existing 64-character codes, batch retries and already-issued current free codes are preserved; clients must support both formats. Credential tokens remain 64 hex characters. Card secrets remain restricted to authenticated management responses.

Cards accept `status=enabled|disabled` filtering and exclude deleted records. Card PATCH preserves the code and validates a nonblank name (up to 100 UTF-8 bytes); a changed deadline must be in the future. Unused, unbound one-time cards (`cycle == ""`, including one-time free blind-box/fixed cards) can change `kind` across `free`/`month`/`quarter`/`year`/`permanent` (switching away from `free` resets `days` to 0) and edit `ends_at`. Redeemed/bound cards and shared cycle free codes (`cycle != ""`) lock `kind` and `ends_at` (`card_locked`). Name edits remain available. These operations never rewrite granted benefits or redemption history. Deleted codes are unavailable even to previous redeemers, cannot be enabled, and make original-batch issuance retries return `conflict`. Soft-deleted records retain their encrypted code and audit metadata in the database, but are excluded from management lists. A deleted current free code makes ordinary retrieval return `card_deleted`; explicit reissue creates a different code in the same cycle. Original redemption records enforce once-per-link-per-cycle across all replacements. Next-cycle retrieval works normally. All new management endpoints require the same admin JWT/API-key authentication as existing card endpoints.

Public base: `/api/public/distribution` (no administrator authentication): GET `/settings` exposes only `portal_url`, `trial_days`, `free_days`, `region_limit`, `free_max_cap_days`, `free_renew_window_days`; POST `/status`, `/redeem`, `/region-requests` use the same payloads above. The link acts as the bearer credential; callers may supply the full HTTP(S) `/d/` URL or the exact token. URLs are parsed, never fetched. Public status omits raw IP/UA. Keep tokens/codes in POST bodies, never put them in public query strings or logs. The public portal also accepts `#token=<64-hex>` or `#link=<encoded-url>` URL fragments (used by `profile-web-page-url`), immediately erasing the hash via `history.replaceState` before querying `/status`.

External HMAC integration base: `/api/v1/integration/distribution` (least-privilege external gacha/blind-box site interface; does not grant admin access). Protected by `DistributionIntegrationAuth`: per-IP limit `60/min` (HTTP 429), `X-Timestamp` (Unix seconds, max `±300s` clock skew), `X-Nonce` (8–128 chars, 10-minute anti-replay window, 20,000-entry cap), max 16 KB body, and `X-Signature` (`HMAC-SHA256(secret, timestamp + "." + nonce + "." + rawBody)` as lowercase/uppercase hex or `sha256=<hex>`, compared via `hmac.Equal`). Disabled integration or failed verification returns HTTP `401` `{"code":401,"msg":"unauthorized"}`.

| Method / suffix | Input / result |
| --- | --- |
| POST `/eligibility` | Read-only pre-check `{link, code?}` (never mutates DB or consumes codes); returns `{eligible, reason, plan?, status?, permanent, activated_at?, expires_at?, remaining_seconds, free_max_cap_days, free_renew_window_days, card_kind?}` where `reason` is `"ok"` or a problem code (`not_found`, `inactive`, `already_covered`, `free_window_not_open`, `card_unavailable`, `card_used`) |
| POST `/redeem` | `{link, code}`; redeems with `source: "integration"` and returns the full `Redemption` object (`granted_days`, `gacha_tier`, `gacha_shots`, `capped`, `already_redeemed`, etc.) |

`Subscription-Userinfo` on `/d/` deliveries: when `expose_expiry: true`, active deliveries and `expired` notices (never `HEAD`, browsers, or `country_denied`) hide upstream airport traffic and return `upload=0; download=0; total=0; expire=<unix>` (or `upload=0; download=0; total=0` for permanent links). When `expose_expiry: false` (default), successful `/d/` responses follow the current resource subscription's `RefreshUsageOnRequest` switch: false sends no `subscription-userinfo`; true reuses existing airport usage refresh/aggregation with `expire` replaced by the recipient's expiry (omitted for permanent rights) while browser/HEAD probes and denial/expiry notices omit usage. Recipient `/status` always exposes expiry independently. Legacy `/c/` usage behavior is unaffected.

Consumer: GET/HEAD `/d/:token` with a recognized client UA and optional `client` format. Omit `client` for automatic detection; the management copy menu also offers native `clash`, `mihomo`, `surge` and `v2ray`. All formats retain the same token and policy checks. Browser UA redirects to portal even with a format override. HEAD never activates. Valid CN-city GET plus successful nonempty rendering activates the trial and registers cities up to `region_limit` (default 2). Cities beyond the limit receive only unusable notices; recipients request city replacement through the portal. GeoIP/UA is a risk heuristic, not identity proof or device identification; admin visit stats additionally flag `suspicious_share` when `unique_hwids > 2`, 24h distinct UA families `>= 5`, 24h allowed/emergency pulls `>= 20`, or 2 distinct CN cities have allowed pulls within `<= 1h`. Expired links return configured fallback nodes or notices; disabled/foreign/unlocated/over-limit-city requests never receive fallback resources. Loon and Shadowrocket auto-detection uses the native Base64 URI list (`v2ray`), without Sub-Store. Explicit `client=loon` and other expanded formats still require configured Sub-Store. When `domain` is configured, Clash/Mihomo/Surge receive a DIRECT rule and `sing-box` JSON configs prepend `{"domain":[domain],"outbound":directTag}` to `route.rules` when a `direct` outbound exists. Dynamic `profile-update-interval` (and Surge `interval=`): `12h` (`43200s`) for active paid tiers (or `trial`/`manual` with `> 48h` left), `6h` (`21600s`) for active `free` or any tier with `<= 48h` left, and `2h` (`7200s`) for notice states. Known non-revoked tokens also emit `profile-web-page-url: <portalFullURL>#token=<64-hex>`.

Business errors use HTTP 400 and `i18nKey: distribution.errors.<code>`: `invalid_input`, `not_found`, `inactive`, `not_activated`, `card_unavailable`, `card_used`, `card_locked`, `card_deleted`, `already_covered`, `free_window_not_open`, `conflict`, `too_frequent`, `region_limit_conflict`. Unexpected errors return 500. Consumer generation failures return 503; unsupported UA returns 403. Reverse proxy IP resolution prioritizes `X-Real-IP` before `X-Forwarded-For`. Public per-instance IP limits return 429 plus `Retry-After`: portal `30/min`, `/d/` pull `30/min`, integration API `60/min`. Known valid credentials on `GET /d/:token` are additionally rate-limited per credential at `6/1min`, `12/10min`, and `30/24h` (`HEAD` and `5xx` render failures do not consume quota), returning HTTP `429` + `Retry-After` rather than HTTP 200 notice nodes so client caches stay intact. Region applications additionally allow one pending request and three new requests/24h per link. Management authentication uses existing 401/403 behavior.

City resolution uses a bounded 24-hour IP cache → GeoLite2 → optional IPv4/IPv6 ip2region → optional ipdata. Provider aliases map to existing GeoNames city keys; unknown/ambiguous mappings and conflicting known locations fail closed. Foreign results are terminal. Invalid links, HEAD, unsupported UAs and disabled links skip external lookups. Missing cities, timeouts and quota failures do not activate or reserve cities. Fallback providers do not weaken the configured city limit; ipdata secrets are deployment-only, never exposed through these APIs. See [configuration](../../docs/configuration.md#distribution-city-fallback-production-fork).

Example renewal (replace the illustrative link/code):

```bash
curl --request POST 'https://sub.example.com/api/public/distribution/redeem' \
  --header 'Content-Type: application/json' \
  --data '{"link":"https://sub.example.com/d/REPLACE_WITH_TOKEN","code":"REPLACE_WITH_CARD"}'
```

Automation: issue credentials via authenticated POST `/credentials`, keep the returned ID/link in the delivery system, obtain cycle codes through authenticated POST `/cards/free-cycle`, and redeem via `/redeem`. Database and encryption-key backup requirements are in `docs/features/distribution.md` (Chinese: `.zh-CN.md`). Existing legacy database import refuses sources/targets containing distribution records before clearing any data; use full-database restore.

## Airports

Base: `/api/v1/airports` (all write bodies are JSON)

- **GET** `/airports` (query: `?page=1&pageSize=20`) — list
- **GET** `/airports/{id}` — one
- **POST** `/airports` — **JSON** create. Key fields (see `dto.AirportRequest`): `name`(required), `url`(required, valid URL), `cronExpr`(required), `enabled`, `group`, `downloadWithProxy`, `proxyLink`, `userAgent`, `fetchUsageInfo`, `skipTLSVerify`, plus filter/rename/dedup fields (`nodeNameWhitelist`, `nodeNameBlacklist`, `protocolWhitelist`, `protocolBlacklist`, `nodeNamePreprocess`, `deduplicationRule`, `nodeNameUniquify`, ...), and country-fill fields (`autoFillCountry`, `backfillExistingCountry`).
- **PUT** `/airports/{id}` — **JSON** update (same schema)
- **POST** `/airports/batch-update` — **JSON** `{ids:[...], applyGroup, group, applySchedule, cronExpr}`
- **DELETE** `/airports/{id}` (query: `?deleteNodes=false`)
- **POST** `/airports/pull-all` — pull all enabled airports now
- **POST** `/airports/{id}/pull` — pull one now
- **POST** `/airports/{id}/refresh-usage`

Airport list and detail responses include `nodeFilterSummary` when at least one subscription pull has completed successfully. It is a JSON string containing the latest report (`total`, `filtered`, `retained`, `globalFiltered`, `airportFiltered`, `generatedAt`, and `nodes[]` with `name`, `protocol`, `stage`, and `reason`). `generatedAt` is the RFC 3339 completion time for that successful pull. Older airports may omit this field. A successful pull replaces it; failed pulls leave the previous report unchanged.

Country-fill fields apply during airport pulls and use Country Rules against upstream node names:

- `autoFillCountry`: fills the country code for newly imported nodes whose country is empty.
- `backfillExistingCountry`: fills the country code for every existing node from the same airport whose country is still empty, including nodes that otherwise do not need a name/link/order update. Saving an airport with `backfillExistingCountry:true` also persists `autoFillCountry:true`.

Neither field overwrites an existing country code, and neither performs landing-IP detection.

---

## Country Rules

Base: `/api/v1/country-rules`

Country Rules define how SublinkPro parses country codes from node names and how it resolves country names for naming variables. Enabled rules are regex-based, sorted by `priority` descending, and matching stops at the first rule that matches the node name.

Fields:

| Field | Meaning |
|:---|:---|
| `countryCode` | Country code stored on the node, usually ISO-style codes such as `HK`, `US`, `JP` |
| `countryName` | Display name used by `$LinkCountryName` and country-related UI |
| `pattern` | Regular expression matched against the node name; use `(?i)` for case-insensitive patterns |
| `priority` | Integer priority from `0` to `1000`; higher numbers match first |
| `enabled` | Whether the rule participates in matching |

Endpoints:

- **GET** `/country-rules` — list rules. Query supports `page`, `pageSize`, and `keyword`.
- **POST** `/country-rules` — **JSON** create, for example `{"countryCode":"HK","countryName":"香港","pattern":"(?i)香港|HK|Hong Kong|🇭🇰","priority":100,"enabled":true}`.
- **PUT** `/country-rules/{id}` — **JSON** update.
- **DELETE** `/country-rules/{id}` — delete.
- **POST** `/country-rules/test` — **JSON** test one pattern against one node name, for example `{"pattern":"(?i)香港|HK","testName":"HK Premium 01"}`.
- **POST** `/country-rules/batch-test` — **JSON** test enabled rules against multiple node names.
- **POST** `/country-rules/batch` — **JSON** import or replace rule lists.
- **GET** `/country-rules/export` — export all country rules as text.
- **POST** `/country-rules/sync` — **JSON** full sync from text, `{"text":"..."}`.

Text export/sync format is one rule per line:

```text
countryCode countryName priority enabled pattern
HK 香港 100 true (?i)香港|HK|Hong Kong|🇭🇰
```

Use Country Rules together with airport `autoFillCountry` / `backfillExistingCountry`, `/nodes/batch-fill-country`, and subscription `NodeNameRule` variables such as `$LinkCountryName`.

---

## Tags

Base: `/api/v1/tags`

- **GET** `/tags/list` — all tags
- **POST** `/tags/add` — **JSON**
- **POST** `/tags/update` — **JSON**
- **DELETE** `/tags/delete` (query: `?name=<tagName>`) — note: deletes by **name**, not id
- **GET** `/tags/groups` — tag groups
- **GET** `/tags/rules` — rule list
- **POST** `/tags/rules/add` — **JSON**
- **POST** `/tags/rules/update` — **JSON**
- **DELETE** `/tags/rules/delete` (query: `?id=<ruleId>`)
- **POST** `/tags/rules/trigger` (query: `?id=<ruleId>`) — apply a rule
- **POST** `/tags/node/add` — **JSON** add a tag to a node
- **POST** `/tags/node/remove` — **JSON**
- **POST** `/tags/node/batch-add` — **JSON**
- **POST** `/tags/node/batch-set` — **JSON** (overwrite mode)
- **POST** `/tags/node/batch-remove` — **JSON**
- **GET** `/tags/node/tags` (query: `?nodeId=123`)

---

## Scripts

Base: `/api/v1/script`

- **GET** `/script/list` (query: `?page=1&pageSize=20`)
- **POST** `/script/add` — **JSON** (demo-restricted)
- **POST** `/script/update` — **JSON** (demo-restricted)
- **DELETE** `/script/delete` — **JSON** (demo-restricted)
- **GET** `/script/usage` (query: `?...`)

---

## Tasks

Base: `/api/v1/tasks`

- **GET** `/tasks` (query: `?page=...&pageSize=...`) — list (path is exactly `/api/v1/tasks`, no trailing segment)
- **GET** `/tasks/stats`
- **GET** `/tasks/running`
- **GET** `/tasks/{id}`
- **GET** `/tasks/{id}/traffic` (query: filters/paging)
- **POST** `/tasks/{id}/stop`
- **DELETE** `/tasks` — **JSON** body for clearing history

Completed `sub_update` tasks include a `filterSummary` object in `result`. In `GET /tasks` and `GET /tasks/{id}`, `result` is the task model's JSON string; the SSE `task_progress` completion event sends the same object directly:

```json
{
  "added": 2,
  "updated": 1,
  "skipped": 5,
  "deleted": 0,
  "filterSummary": {
    "total": 20,
    "retained": 14,
    "filtered": 6,
    "globalFiltered": 4,
    "airportFiltered": 2,
    "nodes": [
      {
        "name": "Example CN 01",
        "protocol": "vmess",
        "stage": "global",
        "reason": "name_blacklist"
      }
    ]
  }
}
```

`total` is the upstream node count before filtering. `filtered` counts only global and airport name/protocol rules, while `retained` is the count after those rules and before deduplication. `nodes` contains one entry per filtered node; `stage` is `global` or `airport`, and `reason` is one of `name_blacklist`, `name_whitelist`, `protocol_blacklist`, or `protocol_whitelist`.

---

## Node Check (speed test / unlock check)

Base: `/api/v1/node-check`

- **GET** `/node-check/meta`
- **GET** `/node-check/profiles` — list profiles
- **GET** `/node-check/profiles/{id}`
- **POST** `/node-check/profiles` — **JSON** create (demo-restricted)
- **POST** `/node-check/profiles/test-probe` — **JSON** test remote probe connectivity (demo-restricted)
- **PUT** `/node-check/profiles/{id}` — **JSON** (demo-restricted)
- **DELETE** `/node-check/profiles/{id}` (demo-restricted)
- **POST** `/node-check/profiles/{id}/run` — run a profile (demo-restricted)
- **POST** `/node-check/run` — **JSON** `{"profileId":0, "nodeIds":[...]}` — general run entry (demo-restricted)

---

## Hosts

Base: `/api/v1/hosts`

- **GET** `/hosts/list`
- **POST** `/hosts/add` — **JSON**
- **POST** `/hosts/update` — **JSON**
- **DELETE** `/hosts/delete` (query: `?id=123`)
- **DELETE** `/hosts/batch-delete` — **JSON** `{"ids":[...]}`
- **GET** `/hosts/export` — hosts as text
- **POST** `/hosts/sync` — **JSON** `{"text":"..."}`
- **GET** `/hosts/settings`
- **POST** `/hosts/settings` — **JSON**
- **POST** `/hosts/pin` — **JSON** `{"id":123, "pinned":true}`

---

## GeoIP

Base: `/api/v1/geoip`

- **GET** `/geoip/config`
- **PUT** `/geoip/config` — **JSON**
- **GET** `/geoip/status`
- **POST** `/geoip/download`
- **POST** `/geoip/stop`

---

## Group Sort

Base: `/api/v1/group-sort`

- **GET** `/group-sort/groups`
- **GET** `/group-sort/detail` (query: `?group=<name>`)
- **POST** `/group-sort/save` — **JSON** `{"groupName":"...", "airportSorts":[...]}`

---

## Settings

Base: `/api/v1/settings` (write bodies are JSON unless noted; most writes are demo-restricted)

**Webhooks:** **GET** `/settings/webhooks` · **POST** `/settings/webhooks` · **PUT** `/settings/webhooks/{id}` · **DELETE** `/settings/webhooks/{id}` · **POST** `/settings/webhooks/{id}/test`

**Base templates:** **GET** `/settings/base-templates` · **POST** `/settings/base-templates` (`{category, content}`)

**System domain:** **GET** `/settings/system-domain` · **POST** `/settings/system-domain`

**Node dedup:** **GET** `/settings/node-dedup` · **POST** `/settings/node-dedup`

**Global node processing:** **GET** `/settings/global-node-processing` · **POST** `/settings/global-node-processing` (`{nodeNameWhitelist, nodeNameBlacklist, protocolWhitelist, protocolBlacklist, nodeNamePreprocess}`)

**Telegram:** **GET** `/settings/telegram` · **POST** `/settings/telegram` · **POST** `/settings/telegram/test` · **GET** `/settings/telegram/status` · **POST** `/settings/telegram/reconnect`

**Cloudflared:** **GET** `/settings/cloudflared` · **POST** `/settings/cloudflared` · **POST** `/settings/cloudflared/start` · **POST** `/settings/cloudflared/stop` · **DELETE** `/settings/cloudflared/token`

**Sub-Store:** **GET** `/settings/substore` · **POST** `/settings/substore` · **POST** `/settings/substore/test`

**Database migration:** **POST** `/settings/database-migration/import` — **multipart/form-data** (upload a backup.zip / .db)

**AI assistant (login-session only — reject API key with 403 by design):**
- **GET** `/settings/ai-assistant`
- **POST** `/settings/ai-assistant` (`{baseUrl, model, requestType, apiKey, temperature, maxTokens, extraHeaders}`; `requestType` is `responses` or `chat_completions`)
- **POST** `/settings/ai-assistant/models`
- **POST** `/settings/ai-assistant/test` (accepts the same provider fields and uses `requestType` to test `/responses` or streamed `/chat/completions`)

> These four configure the stored AI provider key, so they only work in a logged-in web session. An API-key call always gets 403 here — that's expected, not a bug. Configure the AI assistant once in the web UI; afterwards `/template/ai/*` works with API-key auth.

---

## Dashboard / Stats

Base: `/api/v1/total`

- **GET** `/total/sub` — subscription count
- **GET** `/total/node` — node count
- **GET** `/total/fastest-speed` — fastest node
- **GET** `/total/lowest-delay` — lowest-delay node
- **GET** `/total/country-stats`
- **GET** `/total/dashboard-country-stats`
- **GET** `/total/protocol-stats`
- **GET** `/total/system-stats`
- **GET** `/total/tag-stats`
- **GET** `/total/group-stats`
- **GET** `/total/source-stats`
- **GET** `/total/dashboard-grouped-stats`
- **GET** `/total/quality-stats`

---

## Other Endpoints

### Version (public — no API key needed; ideal health check)
**GET** `/api/v1/version`

### Backup
**GET** `/api/v1/backup/download` — download a backup (demo-restricted). (Import is via `POST /settings/database-migration/import`.)

### Server-Sent Events
**GET** `/api/se` (query: `?token=<jwt>`) — SSE stream (auth-protected).

---

## Notes

- **Demo mode:** write endpoints marked demo-restricted are blocked when the instance runs in demo mode.
- **Pagination:** most list endpoints accept `?page=&pageSize=` and then return `{items, total, page, pageSize, totalPages}`.
- **Content type is per-endpoint** — see the Content-Type Trap section above. When in doubt, match the exact entry here rather than guessing.
