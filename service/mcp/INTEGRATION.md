# known-engine 接入 new-api MCP 网关

用户在 new-api 的 `/mcp-marketplace` 添加市场服务、创建个人服务、管理授权和启停连接。独立页面和嵌入页面共用这套路由与管理接口。known-engine 的 `master@3d0f464` 已能获取模型密钥，仍需接入下述宿主握手和任务工具调用。

## 配置

- 设置 `MCP_ENABLED=true`，令 `MCP_PUBLIC_BASE_URL` 和系统的 `ServerAddress` 指向同一个公开 HTTPS 源。各实例共用稳定的 `SESSION_SECRET` 和 `MCP_ENCRYPTION_KEY`。后者为 32 字节随机密钥的标准 Base64 编码，升级时保留原值。
- 嵌入默认关闭。将 `MCP_EMBED_ALLOWED_ORIGINS` 设为受信任的完整 HTTPS 源，多个源用逗号分隔。代理须保留 `frame-ancestors`，检查是否另有阻止嵌入的 CSP 或 X-Frame-Options。只允许受控的直接父窗口。
- 使用同站点的独立 HTTPS 子域，new-api 设置安全会话 Cookie，`SESSION_COOKIE_TRUSTED_URL` 包含 new-api 自身源。无需共享父域 Cookie 或设置工具网关跨域选项 `MCP_ALLOWED_ORIGINS`。
- 两个系统使用相同的 Casdoor issuer 和用户 `sub`。new-api 启用自定义提供方 `casdoor`，`user_id_field=sub`，`well_known={issuer}/.well-known/openid-configuration`，`access_policy` 为空。登记精确回调 `{new-api}/oauth/casdoor`，核实应用支持授权码及 PKCE S256。
- 自定义服务受出站地址限制。只为受信任的内网服务设置 `MCP_ALLOWED_PRIVATE_HOSTS`。HTTP 仅用于隔离开发环境。

## 后端取钥和调用

复用[现有模型取钥接口](../../docs/billing-units-api.md#可信平台身份接口)。Root 服务凭据只用于取钥。下列请求都使用当前用户的 `Authorization: Bearer <data.key>`，保留返回的 `sk-` 前缀。禁止将服务凭据、模型密钥或上游令牌发送给宿主前端。

| 后端请求 | 用途 |
| --- | --- |
| `GET /api/integrations/mcp/connections?page=1&search=` | 分页查询本人连接，读取 `data.items`、`total`、`mine_total`，每页 50 条 |
| `GET /api/integrations/mcp/connections/:id` | 读取单项状态和 `gateway_url` |
| `POST /api/integrations/mcp/embed-ticket` | 为当前宿主会话签发一次性身份匹配票据 |
| 对 `gateway_url` 发起 Streamable HTTP 请求 | 协商协议、列举和调用工具，保留协议版本及网关分配的会话头 |

前三个接口只接受当前 OAuth 绑定对应的用户模型密钥，拒绝携带浏览器来源的请求。仅向任务提供 `status=connected` 且 `authorization_status` 为 `authorized` 或 `not_required` 的服务。校验返回地址的源和路径后使用完整 URL，路径可能包含多段。

工具网关接受同一用户的有效模型密钥，逐请求检查用户、密钥、IP、服务和连接。上游仅收到该服务配置的凭据。浏览器离线后仍可调用。收到暂停或撤销结果时停止使用旧会话，恢复后重新初始化。

## 嵌入握手

1. 宿主嵌入固定地址 `{new-api}/mcp-marketplace?embed=true`。允许弹窗。双方使用精确的目标源，核验消息来源、发送窗口、消息类型和本次随机数。不得把票据放入 URL、日志、浏览器存储或跨用户缓存。
2. iframe 发送 `{type:"mcp.ready",nonce}`。宿主后端验证当前会话，从可信配置和登录身份取得下列字段，调用签票接口。仅 `nonce` 来自本次握手。

```json
{"origin":"https://engine.example.com","nonce":"<iframe nonce>","provider_id":1,"issuer":"https://sso.example.com","subject":"<verified sub>"}
```

3. 宿主将 `{type:"mcp.ticket",nonce,ticket:data.ticket}` 定向发回该 iframe。票据有效 90 秒，只能消费一次。iframe 优先使用 new-api 会话。缺少会话时尝试一次标准授权码登录。自动登录取决于 Casdoor 中该 client_id 的应用配置和 SSO 会话，仍须通过账号和登录安全检查。失败时由用户在独立窗口登录并重新加载。
4. iframe 用本人会话调用 `POST /api/mcp/embed/verify`。核验通过后才挂载市场，并在请求中带上仅存于内存的 `X-MCP-Embed`。验证结果绑定当前会话，有效期 10 分钟，到期重新握手。重新握手不需要再次授权上游。
5. 宿主退出、换号或过期时发送 `{type:"mcp.logout",nonce}` 并销毁对应 iframe。iframe 清除缓存并请求撤销验证结果。窗口关闭时的撤销请求可能无法送达。正式接入时须验证换号、待处理回调和宿主会话过期，若要求立即跨系统撤销，还需宿主后端联动。

## 授权与错误处理

首次连接使用授权码和 PKCE。优先使用 Bearer 挑战中的 `scope`，其次使用本资源的 `scopes_supported`，都缺失时省略。第三方资源可能声明多个范围，接入时核实。网关不枚举授权服务器的业务权限，也不发起增量授权。嵌入时通过独立窗口授权，由 new-api 处理回调，市场重新查询结果。

- 关闭保留凭据。重新开启复用授权。删除授权清除该用户该服务的 OAuth 令牌，保留服务配置。移除服务会删除连接。更换上游或客户端需要重新确认授权。
- 有效访问令牌可直接使用。临近到期或明确收到 `401 Bearer invalid_token` 时合并刷新。并发刷新等待超时返回 `MCP_REFRESH_PENDING`。已拒绝的请求刷新成功后返回 `409 MCP_TOKEN_REFRESHED`，不会自动重放 `tools/call`。
- 普通 401、403、`insufficient_scope`、限流及暂时故障均保留凭据。明确的 `invalid_grant` 或已失效且无法刷新时停用授权，用户确认删除后才重新连接。
- 检查 HTTP 状态和 JSON-RPC 错误码。遇到 `MCP_CONNECTION_PAUSED`、`MCP_AUTHORIZATION_REQUIRED`、`MCP_UPSTREAM_FORBIDDEN` 分别处理暂停、缺少有效授权、上游拒绝。排障使用请求 ID，禁止记录密钥、票据、Cookie、回调查询串或工具参数。
