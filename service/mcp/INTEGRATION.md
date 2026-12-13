# 第三方系统接入 new-api MCP 网关

适用于已能把登录用户映射到 new-api 账号、并由后端保存该用户 `sk-` 密钥的受信任应用。浏览器只需要短期管理令牌。上游 OAuth 凭据保存在 new-api，由网关负责使用和刷新。

## 注册应用

在 new-api 开启 `MCP_ENABLED=true`，设置外部可访问的 HTTPS 源 `MCP_PUBLIC_BASE_URL`，并妥善保管稳定的 `MCP_ENCRYPTION_KEY`。所有实例使用相同配置。每个应用登记一个完整的 HTTPS 回跳地址，不含查询串或片段。不同环境使用独立应用和密钥。

```dotenv
MCP_INTEGRATION_APPS='{"known-engine":{"secret_sha256":"<64 位小写十六进制摘要>","return_url":"https://app.example.com/mcp/callback","scopes":["read","personal","authorize"]}}'
```

应用 ID 允许 1 到 64 个英文字母、数字、下划线或短横线。应用后端生成随机密钥，例如用 `openssl rand -hex 32`，将原文保存在密钥管理系统中。对实际传入 Basic 认证的密钥字符串做 SHA-256，不包含换行。new-api 只配置摘要。没有注册应用时默认关闭第三方接入。

## 后端换取管理令牌

以下路径相对于 `MCP_PUBLIC_BASE_URL`。应用后端先验证自己的用户会话，从服务端映射取得该用户的 new-api 密钥。已有可信身份同步服务可以复用 `POST /api/integrations/model-credentials` 返回的 `data.key`。该身份同步接口需要 root 权限，切勿把它开放给浏览器或允许浏览器指定身份。

```http
POST /api/integrations/mcp/token
Authorization: Basic <base64(app_id:app_secret)>
Content-Type: application/json

{"api_key":"sk-<当前用户的密钥>","scopes":["read","personal","authorize"]}
```

成功后使用 `data.access_token`，有效期 5 分钟。`data.expires_at` 为 Unix 秒。`scopes` 只能缩小注册权限，省略时使用全部已注册权限。只读页面可只申请 `["read"]`。后端换票不能携带浏览器的 Origin 或 Sec-Fetch-Site 标头。应用后端应在自己的换票入口校验会话与 CSRF，并设置 `Cache-Control: no-store`。

## 前端查询、添加和授权

下表路径统一加前缀 `/api/integrations/mcp`。请求使用 `Authorization: Bearer <access_token>`，JSON 请求带 `Content-Type: application/json`。浏览器直连使用 `credentials: 'omit'`，仅登记回跳地址所在的源可以跨域请求。令牌只保存在内存中。若用户密钥限制了后端出口 IP，由应用后端代发管理请求。

| 操作 | 权限 | 说明 |
| --- | --- | --- |
| `GET /marketplace?page=1&search=git` | read | 公共市场，返回 `data.items` 和 `data.total`，每页 50 条 |
| `GET /connections` | read | 当前用户的市场订阅和个人服务，支持相同分页和搜索 |
| `GET /connections/:id` | read | 用户可见的服务详情、连接状态和 `gateway_url` |
| `POST /personal` | personal | 个人服务，返回 `data.id` |
| `POST /personal/import` | personal | 按市场格式提交 `{"mcpServers":{"名称":{"url":"https://example.com/mcp"}}}`，一次 1 到 50 项，返回 `data.ids` |
| `POST /subscriptions/:id` | authorize | 可选，先把市场服务加入我的列表。直接确认授权时也会加入 |
| `POST /connections/:id/authorize` | authorize | 创建用户确认请求，返回 `data.authorize_url` |
| `DELETE /connections/:id` | disconnect | 清除该用户在 new-api 的连接授权，会影响该账号下其他调用方 |

个人服务支持 Streamable HTTP，自动识别授权方式。将凭据放在请求头或使用 OAuth。网关地址可能保留上游路径，不要把秘密放进 URL。

```json
{"name":"团队资料","type":"streamable-http","url":"https://tools.example.com/mcp","timeout":60,"headers":{}}
```

从市场列表或创建响应中取服务 ID。应用为每次授权生成不可预测的一次性 `state`，将它与应用登录会话和服务 ID 绑定。发起授权时 `state` 必填，最多 256 字节，不放个人信息。`return_url` 可省略，传入时必须与登记值逐字相同。

```json
{"state":"<一次性随机值>","return_url":"https://app.example.com/mcp/callback"}
```

用 `window.location.assign(data.authorize_url)` 在顶层页面打开 new-api。确认链接有效期 5 分钟。用户登录同一 new-api 账号并确认后，按需进入上游 OAuth。上游的回调地址始终为 `{MCP_PUBLIC_BASE_URL}/api/mcp/oauth/callback/{服务ID}`。new-api 校验并保存授权后再回跳应用。

```text
https://app.example.com/mcp/callback?result=success&server_id=abcd1234&state=...
```

回跳可能返回 `success`、`cancelled` 或 `failed`。应用先核验并消费本次会话的 `state`，比对 `server_id`，再用管理令牌重新查询连接。令牌过期时由后端重新换取。仅当 `status=connected` 且 `authorization_status` 为 `authorized` 或 `not_required` 时启用调用。取消新的授权请求可能保留已有授权。过期、重放、浏览器绑定失败或应用被撤销时，new-api 可能直接显示错误，应用应允许重新发起授权。

## 后端调用工具

应用后端根据登录用户查询连接，使用返回的完整 `gateway_url` 和该用户的 `Authorization: Bearer sk-...` 初始化 Streamable HTTP 客户端。只信任配置的 new-api 源，不要把密钥发送到浏览器提交的地址。按 MCP 协议执行初始化、`tools/list` 和 `tools/call`，保留网关返回的会话标识。

授权归属于用户与服务。管理权限只限制第三方管理接口。同一用户其他有效的网关密钥也能使用已授权连接。撤销应用注册会阻止继续使用管理令牌，已经发出的用户密钥需要单独停用。

管理接口失败时可读取顶层 `code`，网关生成的 JSON-RPC 错误读取 `error.data.code`。`MCP_AUTHORIZATION_REQUIRED` 需要重新发起授权，`MCP_UPSTREAM_FORBIDDEN` 表示上游拒绝本次操作，`MCP_REFRESH_PENDING` 可稍后重试，`MCP_SESSION_EXPIRED` 需要重新初始化。避免自动重放有副作用的工具调用。

反向代理和应用日志应过滤认证头、换票请求体、OAuth 回调参数、确认链接和回跳参数。回跳页应及时清除查询参数，避免向第三方资源发送这些值。
