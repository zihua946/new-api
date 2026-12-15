# known-engine 接入 new-api MCP 网关

known-engine 前端携带自己的登录 JWT 调用 `/v1/mcp`。后端校验当前用户、Redis SSO 会话和 Casdoor 身份绑定，仅允许本人登录会话管理连接。普通本地账号和其他应用的委托会话无法使用这些接口。用户授权时，浏览器跳转到 new-api 确认页。

| 请求 | 使用的凭据 |
| --- | --- |
| known-engine 后端获取模型密钥、发起 MCP 授权 | Root 服务凭据，每次请求只带这一种凭据 |
| known-engine 后端查询市场、管理个人服务和连接 | 绑定到当前用户 OAuth 身份的模型 API Key |
| new-api 自己的前端访问 `/api/mcp` 下的市场和确认接口 | new-api 登录 JWT 和有效的面板会话，写请求还须带 `X-MCP-Request: 1` 并通过来源校验 |
| known-engine 后端通过 `/mcp/*path` 调用工具 | 复用用户模型 API Key，new-api 另行检查该用户对服务的授权 |

`/api/integrations/mcp` 仅供后端调用。带有非空 `Origin` 或 `Sec-Fetch-Site` 的管理请求会被拒绝（403）。`MCP_ALLOWED_ORIGINS` 可以允许浏览器跨域调用工具网关，无法开放这些管理接口。

## 部署配置

两个系统使用同一 Casdoor issuer，同一用户在两个应用中必须取得相同的 `sub`。new-api 的自定义 OAuth 提供方必须启用，`user_id_field` 为 `sub`，`well_known` 为 `{issuer}/.well-known/openid-configuration`，`access_policy` 为空。提供方 ID、issuer 和 subject 均由后端确定。

在 new-api 启用 `MCP_ENABLED=true`，否则 MCP 路由返回 404。将 `MCP_PUBLIC_BASE_URL` 设为公开的 HTTPS 源，如 `https://gateway.example.com`，留空时使用系统的 `ServerAddress`。所有实例共用稳定的 `MCP_ENCRYPTION_KEY`，值为 32 字节随机密钥的标准 Base64 编码。更换它会导致已有加密凭据无法解密。

known-engine 默认复用模型网关的 `NEW_API_BASE_URL`、`NEW_API_OAUTH_PROVIDER_ID` 和 `NEW_API_ADMIN_TOKEN`。如需独立配置，请同时设置 `NEW_API_MCP_BASE_URL`、`NEW_API_MCP_OAUTH_PROVIDER_ID` 和 `NEW_API_MCP_ADMIN_TOKEN`。只要其中一项有值，另外两项就不再从模型配置补齐。

- 网关地址必须与 new-api 实际生成链接的公开 HTTPS 源一致，不带 `/v1` 等路径。即使内网地址能查询市场，地址不一致时 known-engine 也会拒绝返回的确认链接和工具地址。
- 服务凭据推荐使用仅授予 `model_credentials:write` 的 Root 个人访问令牌（PAT）。已使用旧版 Root Admin Token 取钥的部署可复用原令牌与 `MODEL_CREDENTIALS_LEGACY_TOKEN_SHA256`，具体条件见[旧版令牌兼容规则](../../docs/authentication.md#升级注意事项)。
- 两种配置都必须在 known-engine 后端设置回跳地址。缺少它时，查询市场和调用工具也会因配置不完整而失败。

```dotenv
NEW_API_MCP_RETURN_URL=https://engine.example.com/mcp
```

回跳地址对应 known-engine 的 Vue 路由 `/mcp`。反向代理应保留该路由并将 `/v1/` 转到引擎。浏览器调用 `/v1/mcp` 时如携带 `Origin`，其值必须与回跳地址同源。Casdoor 模式下，`GET /v1/auth/config` 返回的 `mcpEnabled=true` 只说明 known-engine 的本地配置通过检查，仍需验证 new-api 的连通性和凭据。

禁止记录认证头、凭据响应、OAuth 回调查询串、确认链接或回跳参数。不要向浏览器下发 Root 凭据、用户模型密钥或上游 OAuth 令牌。

## 管理接口对照

下表两列请求分别以 `/v1/mcp` 和 `/api/integrations/mcp` 为前缀。`:id` 为列表或创建结果中的服务 ID，由 8 位小写字母或数字组成。除发起授权外，表中发往 new-api 的请求都用绑定的用户密钥。

### 限流

new-api 的 MCP 路由使用独立计数器，不占用普通 API 的全局 IP 额度。每个窗口为 60 秒，配置项在进程启动时读取。面板和集成接口按同一个 new-api 用户累计，多个 API Key 共用该用户的额度。

| 范围 | 默认上限 | 配置 |
| --- | ---: | --- |
| 管理 GET 列表和详情 | 每用户 300 次 | `MCP_READ_RATE_LIMIT` |
| 管理写入 | 每用户 60 次 | 固定。发起授权按目标用户计数，预览、确认、暂停、自动检查分别计次 |
| 工具网关 `/mcp/*` | 每用户 300 次 | `MCP_TOOL_RATE_LIMIT`。初始化、通知、列举、工具调用、打开流、删除会话分别计次 |
| MCP 入口保护 | 每来源 IP 3600 次 | `MCP_IP_RATE_LIMIT`。鉴权前执行，涵盖上述请求和未认证请求 |

OAuth 回调额外保留敏感操作的 IP 限流。普通 API（含模型取钥）保留原有规则。多实例建议使用共享 Redis，单机内存额度只对本进程生效。多个用户共用 known-engine 出口时，按总流量设置入口上限。收到 HTTP 429 时参考 `Retry-After` 秒数提示稍后再试。不要自动重放写入或 `tools/call`。

### 长连接

GET 和 `subscriptions/listen` 共用每实例的并发额度，每用户默认 8 条（`MCP_MAX_STREAMS_PER_USER`），每服务默认 128 条（`MCP_MAX_STREAMS_PER_SERVER`）。超过任一限制会返回 429 和 `Retry-After`。普通 POST 和 DELETE 使用服务配置的请求超时。每个 HTTP 连接池对单个上游主机默认最多建立 256 个 TCP 连接（`MCP_MAX_CONNECTIONS_PER_HOST`），不同超时配置分别建池。

上游连续 300 秒无数据会断流（`MCP_STREAM_IDLE_TIMEOUT`，1 到 86400 秒），SSE 心跳会重置计时。网关每 30 秒复核密钥、用户、服务和连接状态（`MCP_STREAM_RECHECK_INTERVAL`，1 到 300 秒），每次复核执行两次数据库查询。暂停、撤销或服务禁用后，下一次复核会关闭仍在运行的订阅，复核失败也会关闭。API Key 或网关会话到期时终止流。流已开始后不会追加 JSON 错误，客户端应重新确认授权状态后再订阅。

### 已接入的接口

| 浏览器 → known-engine | known-engine → new-api | 行为及浏览器收到的结果 |
| --- | --- | --- |
| `GET /marketplace` | `GET /marketplace` | 已启用的市场服务，返回 `items`、`total`、`mine_total` |
| `GET /connections` | `GET /connections` | 我的服务，包含已加入的市场服务和个人服务，列表结构同上 |
| `GET /connections/:id` | `GET /connections/:id` | 单个服务的连接和授权状态 |
| `POST /subscriptions/:id` | `POST /subscriptions/:id` | 加入市场服务，保留已有授权，返回 `{"success":true}` |
| `POST /personal` | `POST /personal` | 创建个人服务并加入我的服务，返回 `id` |
| `POST /personal/import` | `POST /personal/import` | 批量导入 1 到 50 项，返回 `count` 和 `ids` |
| `POST /connections/:id/authorize` | `POST /connections/:id/authorize` | 后端使用 Root 服务凭据，返回 `authorize_url` |
| `POST /connections/:id/complete` | `GET /connections/:id` | known-engine 消费回跳 `state` 后重新查询，返回连接状态 |
| `DELETE /connections/:id` | `DELETE /connections/:id` | 断开并清除授权，保留“我的服务”记录，返回 `{"success":true}` |

两个列表都支持 `?page=1&search=git`，每页 50 条。`total` 是当前查询匹配数，`mine_total` 是用户已加入的服务总数。

以查询市场为例，new-api 的 `GET /api/integrations/mcp/marketplace` 在验证用户密钥后直接调用与 `GET /api/mcp/marketplace` 共用的 `MCPList` 处理函数，内部没有第二次 HTTP 请求。市场和“我的服务”均为空时，new-api 返回以下 JSON。

```json
{"success":true,"message":"","data":{"items":[],"total":0,"mine_total":0}}
```

known-engine 检查 `success` 并取出 `data`，浏览器直接收到 `{"items":[],"total":0,"mine_total":0}`。列表项和详情仅保留 `id`、`name`、`source`、`description`、`status`、`authorization_status`、`check_status`、`has_connection`，`gateway_url` 留在后端。订阅和断开成功时 new-api 返回 `data: null`，表中的成功对象由 known-engine 生成。

订阅市场服务或创建个人服务不会自动取得授权。`has_connection=true` 只表示已有记录。当前 known-engine 页面可以直接点击“连接并授权”，用户确认后 new-api 会自动加入服务，无需预先订阅。创建个人服务后页面也会发起授权。

个人服务使用 Streamable HTTP，自动识别授权方式。向 `POST /personal` 提交如下配置。上游密钥应放在 `headers` 中，避免写入 URL。

```json
{"name":"团队资料","url":"https://tools.example.com/mcp","type":"streamable-http","timeout":60,"headers":{}}
```

批量导入时使用 `{"mcpServers":{"团队资料":{"url":"https://tools.example.com/mcp"}}}`。每项支持 `url`、`type`、`timeout` 和 `headers`。

### 连接健康状态

同一用户重复连接已启用的服务时，只要服务配置和授权仍然有效，现有 MCP 会话就可以继续使用。暂停、重置授权或更换凭据仍会使原会话失效。

new-api 控制台对自动识别且无需 OAuth 的服务复用本次协议协商。连接响应中的 `checked=true` 表示已完成检查。用户也可以在已连接服务的详情中手动检查。检查只协商协议，并在服务声明工具能力时读取工具列表，不调用工具。

开关表示是否启用。绿色表示最近检查通过，灰色表示未检查、未连接、已暂停或服务已停用，琥珀色表示超时、限流、上游暂不可用或需授权，红色表示协议错误、访问被拒等检查失败。列表和详情可返回 `checked_at`（Unix 秒）、`check_duration_ms`（毫秒）和 `check_error`（预定义原因代码）。缺少耗时表示没有记录该次耗时。健康状态来自最近一次检查或授权反馈，不做后台轮询。

## known-engine 维护指南：将开关与断开分开

**当前进度**　new-api 已支持暂停。known-engine 当前只实现了断开，以下 `PUT /v1/mcp/connections/{id}` 是待接入的接口。保留原来的 DELETE，不能把它用作关闭开关的请求。

| 用户操作 | known-engine 后端向 new-api 发出的请求 | 生效范围 |
| --- | --- | --- |
| 关闭开关 | `PUT /api/integrations/mcp/connections/{id}`，请求体为 `{"enabled":false}` | 仅暂停当前用户，保留成员记录和有效授权，旧 MCP 会话及待完成的上游 OAuth 回调失效 |
| 打开开关 | 复用 `POST /api/integrations/mcp/connections/{id}/authorize` 和下文的确认、回跳流程 | 用户在 new-api 确认。有效授权可以复用，只有需要上游授权时才跳转到提供方 |
| 明确选择断开并清除授权 | `DELETE /api/integrations/mcp/connections/{id}` | 清除该用户在网关保存的 OAuth 授权，保留成员记录和服务配置。不会删除服务配置中的静态请求头 |

同一用户的所有应用和 API Key 都受开关影响，其他用户和上游 MCP Server 继续运行。暂停阻止后续网关请求，已经转发的工具操作不会被撤回。管理员禁用市场服务时，所有用户暂时无法调用，恢复时保留原有的授权和各自的开关状态。修改超时也保留授权。更换上游 URL、认证模式、凭据或 OAuth 客户端后需重新连接。

### 维护人实施步骤

1. 在 known-engine 的 `services/routers/mcp.py` 添加 `PUT /v1/mcp/connections/{server_id}`。复用 `User`、`ServerID`、`mcp_user` 和现有错误映射，要求请求体为布尔值 `false` 的 `enabled` 字段。当前用户从登录会话获取，禁止浏览器指定用户或凭据。
2. 调用已有的 `services/mcp_gateway.py` 中的 `manage(user, 'PUT', f'/connections/{server_id}', body={'enabled': False})`。它会使用该用户绑定的模型密钥，无需单独取钥或传 Root 凭据。new-api 成功返回 HTTP 200 和 `{"success":true,"message":"","data":null}`，known-engine 可与断开接口一样返回 `{"success":true}`。
3. 在 `frontend/src/api/mcp.ts` 增加暂停方法，在 `frontend/src/views/MCPPage.vue` 将关闭绑定到暂停、开启绑定到现有 `startAuthorization`。不要发送 `{"enabled":true}`，new-api 会返回 400。保留独立的断开按钮和二次确认。操作期间禁用重复点击，失败、取消或回跳后重新查询连接详情，页面以服务端结果为准。
4. 开关和圆点只使用 `status === 'connected'`，开启为绿色，关闭为灰色。暂停且授权仍有效时会同时看到 `status=paused` 与 `authorization_status=authorized` 或 `not_required`。不要仅凭授权状态打开开关。服务 `unavailable` 时禁用开关。对已断开的记录重复暂停不会生成新授权。

### 验收清单

- 授权后关闭，详情为 `paused`，`has_connection=true`，原用户用任一有效 API Key 直接请求工具网关均返回 403，上游不收到新的工具请求。另一位已连接用户仍可调用。
- 再开启并完成确认，原授权有效时不重复请求上游授权。重新初始化 MCP 会话后调用成功。用户取消确认时保持暂停。
- 明确断开后，详情为 `disconnected`，保存的 OAuth 授权已清除，重新连接需要重新取得授权。静态请求头和无需授权的服务按原配置连接。
- 在 `tests/L4_gateway/test_casdoor_api.py` 和 `frontend/src/views/__tests__/MCPPage.test.ts` 覆盖 PUT 与 DELETE 的区分、非法参数、跨用户访问、429 以及取消回跳。验证浏览器始终收不到用户 API Key、上游令牌或 Root 凭据。

## 模型密钥和缓存

以查询市场为例，缓存未命中时，known-engine 先用 Root 服务凭据调用 [`POST /api/integrations/model-credentials`](../../docs/billing-units-api.md#可信平台身份接口)。请求携带已验证的 `provider_id`、`issuer`、`subject` 和可选的 `display_name`。成功响应的 `data` 只有 `user_id`、`token_id` 和 `key`。`token_id` 是 new-api 中个人模型 Token 的记录 ID，实际鉴权只用 `key`。缓存命中时直接发送下面这一次请求。

```http
GET /api/integrations/mcp/marketplace
Authorization: Bearer sk-<用户的绑定密钥>
```

new-api 每次都检查密钥状态、有效期、IP 限制和用户状态。该用户必须恰有一条 OAuth 绑定的 `model_token_id` 与密钥 ID 一致，且提供方配置有效。其他同名密钥无法用于管理。持有该绑定密钥的后端可管理此用户的服务，包括断开连接。请限制密钥的使用范围和出口 IP。

- **缓存位于 known-engine 后端**。每个进程最多保留 1024 个加密的用户密钥，按本地用户、网关地址、服务凭据指纹、提供方 ID、issuer 和 subject 隔离。每次仍校验本地用户和身份绑定，连接状态和授权结果不缓存。
- `NEW_API_MCP_KEY_CACHE_TTL_SECONDS` 未设置时默认为 `86400`（24 小时），从取钥时算起，命中不续期。设为 0 或负数可关闭。进程重启或条目被淘汰后会重新取钥。缓存加密优先使用 `ENCRYPTION_KEY`，否则从 `JWT_SECRET` 派生，两者均为空时不缓存。
- 新建的模型密钥默认永不过期。缓存到期只会重新取钥，已有密钥被删除、停用或过期时，取钥接口返回 409，不自动补发。若仅在 new-api 中更换 Casdoor 绑定并保留原密钥，缓存命中时无法识别这次换绑。
- 使用用户密钥的管理请求收到 401 或 403 后清除对应缓存。只有缓存命中的 GET 收到 401 且重新取到不同密钥时，才重试一次。写操作和工具调用不会自动重放。若 new-api 的密钥认证仍然失败，known-engine 将 401 映射为 502，避免让用户退出登录。
- 查询密钥、身份绑定、提供方、服务或连接时数据库暂时不可用，new-api 返回 HTTP 503 和 `MCP_DATABASE_UNAVAILABLE`。保留密钥缓存，按照 `Retry-After` 提示稍后重试读取。
- 登录开户、模型任务取钥和发起授权均不使用这份 MCP 缓存。

## 授权和回跳

known-engine 前端发起授权时只需提供路径中的服务 ID。后端生成随机 `state`，从配置读取 `return_url`，使用与模型取钥相同的 Root 服务凭据直接发送一次请求。new-api 在内部解析该用户的模型密钥并校验身份，调用方无需先取钥。

```http
POST /api/integrations/mcp/connections/abcd1234/authorize
Authorization: Bearer <Root 服务凭据>
Content-Type: application/json

{"provider_id":1,"issuer":"https://login.example.com","subject":"用户的 Casdoor sub","return_url":"https://engine.example.com/mcp","state":"<known-engine 生成的 43 位随机串>"}
```

new-api 只接受 HTTPS 的 `/mcp` 回跳地址，禁止用户信息、查询串和片段。无需预先登记回跳域名，支付跳转域名配置不参与校验。持有服务凭据的后端可指定目的地，必须妥善保管该凭据。new-api 将目的地、用户、服务版本和 `state` 绑定到本次请求，浏览器和上游均无法改写目的地。

1. known-engine 将 `data.authorize_url` 返回前端。浏览器跳转到 new-api 的 `/mcp-marketplace?mcp_request=...`。用户须登录对应的 new-api 账号。确认页调用 `POST /api/mcp/integration/consent`，提交 `ticket` 和 `action`。票据有效期 5 分钟，`preview` 只预览，`confirm` 或 `cancel` 一次性消费。
2. 无需上游跳转时，确认页按 `data.return_url` 回到 known-engine。需要上游 OAuth 时，确认页跳转到 `data.authorization_url`。new-api 使用独立的 OAuth state、PKCE 和浏览器 Cookie 校验回调，OAuth 流程有效期 10 分钟。回调地址为 `{new-api 公开源}/api/mcp/oauth/callback/:id`。
3. new-api 在确认和 OAuth 回调时重新检查服务凭据、账号、身份绑定和用户密钥。能验证原授权请求时，OAuth 回调通过 HTTP 303 跳回 known-engine，例如 `https://engine.example.com/mcp?result=success&server_id=abcd1234&state=...`。缺少绑定 Cookie 或重放回调会跳到 new-api 自己的市场失败页，重复的 `state`、`code`、`iss` 或 `error` 参数会返回 400。
4. known-engine 页面移除查询参数，将回跳的 `{"state":"<原始 state>"}` 提交给 `complete`。known-engine 在 Redis 中将随机值与当前 SSO 会话、服务 ID 绑定，有效期 15 分钟，匹配后原子消费。new-api 没有 `complete` 路由。
5. `result` 的 `success`、`cancelled`、`failed` 仅用于提示本次操作。即使取消或失败，也要以重新查询的状态为准，旧授权可能仍有效。只有 `status=connected` 且 `authorization_status` 为 `authorized` 或 `not_required` 时，known-engine 才会尝试调用工具。该状态不保证上游实时可用。

## 后端工具调用

known-engine 提供 `open_mcp_session` 供任务代码显式调用。传入已验证的任务所有者 ID 和服务 ID。每次建连前，客户端查询连接详情，校验 `gateway_url` 的来源和路径，再使用同一用户密钥初始化 MCP 会话。地址可能保留上游路径，直接使用返回值，避免自行拼接。

```python
from services.mcp_gateway import open_mcp_session

async with open_mcp_session(task.user_id, server_id) as session:
    tools = await session.list_tools()
    result = await session.call_tool(tool_name, arguments)
```

工具网关检查 API Key 所属用户、服务和连接是否启用、服务版本是否匹配，并按需刷新上游 OAuth 令牌。该路径允许同一用户的其他有效 API Key，不要求命中 `model_token_id`。new-api 使用服务配置的请求头和上游授权访问 MCP 服务，不向上游转发调用方的模型密钥。

known-engine 的取钥缓存不会延长网关授权。工具网关逐请求校验密钥、用户、服务及连接，在进入或等待 OAuth 刷新后重新校验这些状态。HTTP 连接池复用上游网络连接，每次请求单独设置凭据和 MCP 会话头。

其他实例正在刷新同一授权时，网关最多等待 2 秒以复用已提交的新令牌。若刷新仍在进行，返回 HTTP 503、`MCP_REFRESH_PENDING` 和 `Retry-After`，保留上一次健康检查结果。网关不会自动重放工具调用。

普通调用实时读取密钥与用户、服务与连接，共两次查询。数据库读取异常会返回 503 和 `MCP_DATABASE_UNAVAILABLE`，此时应保留用户密钥缓存。短期令牌按有效期的十分之一提前刷新，最短 1 秒、最长 30 秒。请求取消不会中断已发起的共享刷新。明确的 `invalid_grant` 要求重新授权，普通 400、401 和临时故障保留授权。普通的上游 401 或业务拒绝不会清除已保存的授权。上游明确返回 401 和 Bearer `invalid_token` 时需要重新授权。

### 首次授权与工具权限

工具网关的以下三种情况都返回 HTTP 403。调用方应读取 JSON-RPC 的 `error.data.code`。控制台手动检查在发起上游请求前发现暂停或未授权时返回 HTTP 409，使用相同的业务错误码。

| 错误码 | 处理方式 |
| --- | --- |
| `MCP_CONNECTION_PAUSED` | 提示用户重新开启连接。保留已有授权，暂停期间不刷新令牌或调用上游。 |
| `MCP_AUTHORIZATION_REQUIRED` | 尚未连接、授权待完成或原授权已失效。引导用户连接并授权。 |
| `MCP_UPSTREAM_FORBIDDEN` | 上游拒绝当前操作。保留有效授权，检查工具权限或上游配置。 |

new-api 在首次 OAuth 授权时优先申请上游 `WWW-Authenticate` 指定的 `scope`。若上游未指定，则采用受保护资源元数据中的 `scopes_supported`。两者均未提供时，授权请求省略 `scope`。授权服务器可能只批准部分权限，最终可用的工具由上游决定。

- 如果服务允许匿名握手，直到调用工具或检查连接时才要求 OAuth，网关会保存首次授权所需的信息，返回 403 和 `MCP_AUTHORIZATION_REQUIRED`。用户可通过原有连接入口授权。
- 已有 OAuth 授权时，工具返回 HTTP 403 和 `insufficient_scope`，网关向调用方返回 403 和 `MCP_UPSTREAM_FORBIDDEN`。网关保留原有授权、会话和最近的健康检查结果，不追加权限或重放工具调用。手动检查本身被拒时，详情会显示该次检查失败。
- 需要重新发起授权时，用户可以在 new-api 中移除市场服务后重新添加，或重置个人服务。这两种操作都会先清除原连接凭据，重新授权仍使用上游声明的权限。暂停再恢复会复用有效授权。

### 排查工具调用

在 new-api 服务日志中按 `MCP gateway` 和 `request_id` 关联调用。日志包含校验后可用的 `user_id`、`token_id`、`server_id`、方法、工具名、耗时、HTTP 和上游状态、网关错误码。不会记录请求参数、响应正文、完整 URL、会话标识或凭据。

`tools/call` 返回 HTTP 200 时，`tool_outcome` 区分 `success`、`tool_error`、`rpc_error` 和 `unknown`。仅分析不超过 64 KiB 的完整 JSON 或 SSE，并匹配原请求 ID。响应过大、格式不匹配或流未完整结束时按 `unknown` 处理，原响应仍正常转发。JSON-RPC 错误仅记录数值 `rpc_error_code`。
