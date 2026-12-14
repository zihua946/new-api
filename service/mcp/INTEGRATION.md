# known-engine 接入 new-api MCP 网关

浏览器继续使用 known-engine 登录 JWT，所有市场管理请求都发往 known-engine 的 `/v1/mcp`。known-engine 后端验证 JWT、当前用户、Redis SSO 会话和 Casdoor 身份绑定。仅限本人登录会话，普通本地账号和其他应用委托会话不能管理个人连接。new-api 负责用户确认、上游 OAuth、凭据保存、刷新和工具转发。

## 部署配置

两个系统使用同一 Casdoor issuer。new-api 的 OAuth 提供方启用 `sub` 作为用户标识。请核对两个应用为同一用户拿到的 `sub` 一致。用户映射使用服务端的提供方 ID、issuer 和 subject，浏览器不能指定身份。

在 new-api 启用 `MCP_ENABLED=true`，设置外部可访问的 HTTPS 源 `MCP_PUBLIC_BASE_URL`，保管稳定的 `MCP_ENCRYPTION_KEY`。所有实例使用相同配置。MCP 无需登记应用或回跳域名。已有的支付跳转域名配置与 MCP 无关。

使用同一模型网关时，known-engine 复用 `NEW_API_BASE_URL`、`NEW_API_OAUTH_PROVIDER_ID` 和 `NEW_API_ADMIN_TOKEN`。如果模型取钥已经使用下列任一服务凭据，保留原有配置，只在 known-engine 后端增加回跳地址。

- 旧版 Root Admin Token 必须与 new-api 现有的 `MODEL_CREDENTIALS_LEGACY_TOKEN_SHA256` 指纹匹配，且原账号和令牌仍然有效。无需为 MCP 轮换令牌或另配指纹。移除该指纹会同时影响依赖旧令牌的模型取钥和 MCP 授权。
- 新版 Root 个人访问令牌（PAT）仅授予 `model_credentials:write` 权限。新部署建议使用这一方式。

```dotenv
NEW_API_MCP_RETURN_URL=https://engine.example.com/mcp
```

- 旧版令牌的指纹兼容仅适用于模型取钥和发起 MCP 授权，其他接口沿用原有鉴权规则。MCP 授权始终需要后端服务凭据和用户在浏览器中的确认。
- 仅在需要独立测试环境时同时设置 `NEW_API_MCP_BASE_URL`、`NEW_API_MCP_OAUTH_PROVIDER_ID`、`NEW_API_MCP_ADMIN_TOKEN`。地址与该环境的 new-api 公开 HTTPS 源一致。独立环境应配置自己的专用 PAT，避免影响其他环境的用户。
- 回跳地址对应 known-engine 的 Vue 路由 `/mcp`。反向代理保留 SPA 路由并将 `/v1/` 转到引擎。禁止记录认证头、凭据响应、OAuth 回调查询串、确认链接或回跳参数。浏览器不接触管理员凭据、用户 `sk-` 或上游 OAuth 令牌。

## 浏览器和 known-engine 的接口

以下路径统一加前缀 `/v1/mcp`。通过现有 Axios 客户端携带 known-engine 登录 JWT。接口直接返回结果对象。所有服务 ID 均来自用户可见的列表或创建结果。

| 操作 | 说明 |
| --- | --- |
| `GET /marketplace?page=1&search=git` | 市场列表，返回 `items`、`total`、`mine_total`，每页 50 条 |
| `GET /connections` | 我的服务，支持相同分页和搜索 |
| `GET /connections/:id` | 当前服务的连接和授权状态 |
| `POST /personal` | 创建个人服务，返回 `id` |
| `POST /personal/import` | 如 `{"mcpServers":{"资料":{"url":"https://example.com/mcp"}}}`，一次 1 到 50 项，返回 `ids` |
| `POST /subscriptions/:id` | 可选，先加入我的服务。确认授权时也会加入 |
| `POST /connections/:id/authorize` | 由后端生成随机 state 和固定回跳地址，返回 `authorize_url` |
| `POST /connections/:id/complete` | 传 `{"state":"回跳携带的值"}`，一次性校验后从 new-api 重新查询连接 |
| `DELETE /connections/:id` | 清除此账号在 new-api 中的连接授权，影响该用户的其他调用方 |

个人服务支持 Streamable HTTP，自动识别授权方式。网关地址可能保留上游路径，请将凭据放入请求头或使用 OAuth。

```json
{"name":"团队资料","url":"https://tools.example.com/mcp","type":"streamable-http","timeout":60,"headers":{}}
```

## 授权和回跳

1. 浏览器顶层跳转到返回的 `authorize_url`。用户登录绑定同一 Casdoor 身份的 new-api 账号并确认，确认链接有效期 5 分钟。
2. 需要 OAuth 时，上游回调固定为 `{MCP_PUBLIC_BASE_URL}/api/mcp/oauth/callback/{服务ID}`。new-api 使用 PKCE 和浏览器绑定校验回调并加密保存凭据，随后回跳 `https://engine.example.com/mcp?result=success&server_id=abcd1234&state=...`。
3. 前端移除查询参数，调用 `complete`。known-engine 使用 Redis 将 state 绑定到当前 SSO 会话和服务 ID，有效期 15 分钟，匹配后原子消费。退出、换账号和重复回跳不能复用该请求。
4. `result` 只用于提示本次操作。以重新查询的 `status=connected` 且 `authorization_status` 为 `authorized` 或 `not_required` 判定可调用。失败或取消时可能仍有先前的有效授权。无效的 OAuth 回调由 new-api 本地拒绝。

## 后端协议和工具调用

首次查询市场、管理个人服务或查验连接时，known-engine 使用服务凭据调用 `POST /api/integrations/model-credentials`，按已验证的 Casdoor 身份取得与模型调用相同的 `sk-` 密钥。启用 MCP 的 new-api 同时返回 `mcp_binding`，用于核对提供方、issuer 和 subject。后续管理请求直接使用用户密钥，并在 `X-MCP-Binding` 请求头中带回该值。new-api 每次都验证当前密钥和绑定，身份变更时拒绝旧请求。该请求头不能代替密钥。

known-engine 每个进程最多缓存 1024 个加密的用户密钥，按本地用户、网关、服务凭据指纹和 Casdoor 身份隔离。默认复用 24 小时，设置 `NEW_API_MCP_KEY_CACHE_TTL_SECONDS=0` 可关闭。缓存期限不改变密钥本身的有效期。旧版 new-api 缺少 `mcp_binding` 时仍逐次取钥。升级时请先更新所有 new-api 实例并确保反向代理保留该请求头，再更新 known-engine。

管理接口返回 401 或 403 时清除对应缓存。仅当使用缓存密钥的 GET 收到 401 且重新取到不同的密钥时，重试一次查询。写操作和工具调用不会自动重放。用户删除或停用密钥后，取钥接口会拒绝原绑定，不会自动补发。登录开户、模型任务取钥和发起授权沿用原有校验。

```http
GET /api/integrations/mcp/marketplace
Authorization: Bearer sk-<用户的绑定密钥>
X-MCP-Binding: <mcp_binding>
```

new-api 校验密钥状态、有效期、IP 限制、用户状态和 OAuth 绑定中的 `model_token_id`。持有相同绑定密钥的后端具有相同的个人管理权限，包括断开连接。请限制密钥的使用范围和出口 IP。同名普通密钥不具备这些管理权限。

**发起授权复用模型取钥的服务凭据。** known-engine 从当前登录会话解析用户身份，生成随机 state，只读取后端配置的 HTTPS 回跳地址。一次请求即可取得确认链接。

```http
POST /api/integrations/mcp/connections/abcd1234/authorize
Authorization: Bearer <已配置指纹的旧版 Root Admin Token 或专用 Root PAT>
Content-Type: application/json

{"provider_id":1,"issuer":"https://login.example.com","subject":"用户的 Casdoor sub","return_url":"https://engine.example.com/mcp","state":"后端生成的随机值"}
```

new-api 解析同一用户的模型密钥并检查其有效性，将回跳地址、用户、服务和 state 绑定在加密的授权请求中。仅允许 HTTPS 的 `/mcp` 路径，禁止用户信息、查询串和片段。确认及 OAuth 回调时重新校验发起授权的管理员凭据、账号和密钥，使用发起时保存的地址回跳。浏览器参数和上游回调都不能改写目的地。管理接口拒绝带浏览器 Origin 或 Sec-Fetch-Site 的请求。任何持有上述服务凭据的后端都能设置目的地。仅将凭据保留在受信任的后端，禁止转发给浏览器、Agent 或上游 MCP 服务。

在已确认任务所有者的 known-engine 后端调用工具。客户端会查询连接，校验返回地址属于配置的 new-api 网关，再使用用户密钥初始化 MCP 会话。

```python
from services.mcp_gateway import open_mcp_session

async with open_mcp_session(task.user_id, server_id) as session:
    tools = await session.list_tools()
    result = await session.call_tool(tool_name, arguments)
```

连接授权归属于用户和服务。退出 known-engine 会撤销该登录会话后续的管理请求，已授权的后台任务和用户密钥仍然有效。若要停止网关访问，请断开连接或单独停用对应密钥。避免自动重放有副作用的工具调用。
