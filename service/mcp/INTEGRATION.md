# known-engine 接入 new-api MCP 网关

浏览器继续使用 known-engine 登录 JWT，所有市场管理请求都发往 known-engine 的 `/v1/mcp`。known-engine 后端验证 JWT、当前用户、Redis SSO 会话和 Casdoor 身份绑定。仅限本人登录会话，普通本地账号和其他应用委托会话不能管理个人连接。new-api 负责用户确认、上游 OAuth、凭据保存、刷新和工具转发。

## 部署配置

两个系统使用同一 Casdoor issuer。new-api 的 OAuth 提供方启用 `sub` 作为用户标识。请核对两个应用为同一用户拿到的 `sub` 一致。用户映射使用服务端的提供方 ID、issuer 和 subject，浏览器不能指定身份。

在 new-api 启用 `MCP_ENABLED=true`，设置外部可访问的 HTTPS 源 `MCP_PUBLIC_BASE_URL`，保管稳定的 `MCP_ENCRYPTION_KEY`。所有实例使用相同配置。每个应用登记一个完整 HTTPS 回跳地址，不含查询串或片段。

```dotenv
MCP_INTEGRATION_APPS='{"known-engine":{"secret_sha256":"<64 位小写十六进制摘要>","return_url":"https://engine.example.com/mcp","scopes":["read","personal","authorize","disconnect"]}}'
```

known-engine 后端环境变量示例

```dotenv
NEW_API_MCP_APP_ID=known-engine
NEW_API_MCP_APP_SECRET=<独立随机密钥>
NEW_API_MCP_RETURN_URL=https://engine.example.com/mcp
NEW_API_MCP_BASE_URL=https://gateway.example.com
NEW_API_MCP_OAUTH_PROVIDER_ID=1
NEW_API_MCP_ADMIN_TOKEN=<仅具有 model_credentials:write 权限的 root PAT>
```

- 用 `openssl rand -hex 32` 生成独立应用密钥，原文只保存在 known-engine 后端密钥管理系统。new-api 保存该字符串的 SHA-256 摘要，计算时不含换行。不要复用 Casdoor Client Secret。
- 最后三项指定独立 MCP 环境。地址应与 new-api 的公开 HTTPS 源一致。只有三项全部省略时才复用模型网关的 `NEW_API_BASE_URL`、`NEW_API_OAUTH_PROVIDER_ID` 和 `NEW_API_ADMIN_TOKEN`。独立环境必须配置自己的专用 PAT，避免测试流量触发其他环境的用户开户。
- 回跳地址对应 known-engine 的 Vue 路由 `/mcp`。反向代理保留 SPA 路由并将 `/v1/` 转到引擎。禁止记录认证头、换票请求体、OAuth 回调查询串、确认链接或回跳参数。浏览器不接触应用密钥、PAT、用户 `sk-`、管理令牌或上游 OAuth 令牌。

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

known-engine 使用专用 PAT 调用 `POST /api/integrations/model-credentials` 解析用户密钥，再以应用 Basic 认证、该用户的 `api_key` 和本次操作所需的单一 `scopes` 值调用 `POST /api/integrations/mcp/token`。返回的 5 分钟管理令牌仅在后端当次请求中使用。管理接口在 `/api/integrations/mcp` 下，拒绝带浏览器 Origin 或 Sec-Fetch-Site 的请求。上表的 `complete` 由 known-engine 独立实现。

在已确认任务所有者的 known-engine 后端调用工具。客户端会查询连接，校验返回地址属于配置的 new-api 网关，再使用用户密钥初始化 MCP 会话。

```python
from services.mcp_gateway import open_mcp_session

async with open_mcp_session(task.user_id, server_id) as session:
    tools = await session.list_tools()
    result = await session.call_tool(tool_name, arguments)
```

连接授权归属于用户和服务。退出 known-engine 会撤销该登录会话后续的管理请求，已授权的后台任务和用户密钥仍然有效。若要停止网关访问，请断开连接或单独停用对应密钥。避免自动重放有副作用的工具调用。
