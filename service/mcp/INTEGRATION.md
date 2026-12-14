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

new-api 面板与集成接口的 MCP 管理写请求共用每用户每分钟 60 次的额度。发起授权按目标用户计数，连接、暂停和自动检查各计一次。超限时返回 HTTP 429，可参考 `Retry-After` 响应头等待后重试。列表和详情查询、OAuth 回调与工具调用不消耗这份额度，仍受各自的限流规则约束。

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

new-api 面板的开关只控制当前用户的网关连接。关闭后连接进入 `paused` 状态，保留已保存的授权。此时该用户使用任何密钥经网关调用该服务都会被拒绝，不会停止上游 MCP Server 或影响其他用户。known-engine 的断开操作还会清除该用户在 new-api 保存的连接授权。

退出 known-engine 会使该登录会话失效，已授权的后台任务仍可使用有效密钥。停用某个密钥只会阻止该密钥继续调用。
