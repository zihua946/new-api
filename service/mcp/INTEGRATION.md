# known-engine 接入 new-api MCP 网关

known-engine 前端通过 iframe 嵌入 new-api 的 MCP 市场。用户在市场里添加服务、授权、暂停或删除连接。known-engine 后端用该用户调用模型的 API Key 查询连接并调用工具。浏览器关闭后，已启用的连接仍可供后台任务使用。

new-api 已提供下列接口。known-engine 仍需实现宿主握手并将工具调用接入任务流程。握手时，宿主前端向 iframe 传递一次性嵌入票据。模型密钥、Root 服务凭据和上游 OAuth 令牌均留在后端。

## 部署

- 按 [.env.example](../../.env.example) 设置 `MCP_ENABLED=true`。`MCP_PUBLIC_BASE_URL` 默认取 `ServerAddress`，应与浏览器访问 new-api 的 HTTPS 源一致。各实例共用稳定的 `SESSION_SECRET` 和 `MCP_ENCRYPTION_KEY`，后者为 32 字节密钥的 Base64 编码。
- `MCP_EMBED_ALLOWED_ORIGINS` 以英文逗号分隔，逐个列出可信父页面的 HTTPS 源，例如 `https://www.example.com,https://example.com`。留空时禁止嵌入。代理需保留 `frame-ancestors`，避免额外的 CSP 或 X-Frame-Options 阻止嵌入。
- 宿主和 new-api 使用同站点的不同源，无需共享父域 Cookie。按[登录会话配置](../../docs/authentication.md)设置 `SESSION_COOKIE_SECURE=true`，在 `SESSION_COOKIE_TRUSTED_URL` 中包含 new-api 自身的公开源。
- 两端使用相同的 Casdoor issuer 和 `sub`。new-api 启用自定义提供方 `casdoor`，`user_id_field=sub`，`well_known={issuer}/.well-known/openid-configuration`，`access_policy` 为空。在 Casdoor 为 new-api 应用登记精确回调 `{new-api}/oauth/casdoor`，启用授权码和 PKCE S256。要自动登录，还需开启该应用的 `enableAutoSignin` 并有可用的 Casdoor SSO 会话。

## 后端调用

宿主后端根据已验证的登录身份，调用[模型取钥接口](../../docs/billing-units-api.md#可信平台身份接口) `POST /api/integrations/model-credentials` 取得用户的 `data.key`。以下请求统一发送 `Authorization: Bearer <data.key>`，保留已有的 `sk-` 前缀。携带 `Origin`、`Sec-Fetch-Site` 或 `Sec-Fetch-Mode` 的请求和跨域预检均会被拒绝。

| 后端请求 | 用途 |
| --- | --- |
| `POST /api/integrations/mcp/embed-ticket` | 为本次握手签发一次性票据，读取 `data.ticket` |
| `GET /api/integrations/mcp/connections?page=1&search=` | 查询本人已添加的服务，每页 50 条。`data.items` 为当前页，`data.total` 为匹配数，`data.mine_total` 为搜索前总数 |
| `GET /api/integrations/mcp/connections/:id` | 查询单项状态和 `data.gateway_url`。可见但未添加的服务也可能返回成功，检查 `data.has_connection` |
| 对 `/mcp/{server_id}` 发送 `GET`、`POST` 或 `DELETE` | 使用返回的 `gateway_url` 进行 Streamable HTTP 通信。`DELETE` 发给上游结束协议会话，不删除用户授权 |

`/api/integrations/mcp` 下只有签票和查询连接三个接口，要求密钥与当前用户的 OAuth 身份存在唯一的 `model_token_id` 绑定。仅登录过 Casdoor 的用户可能还没有这项绑定，应先完成取钥。

工具网关接受同一用户的有效模型密钥，逐请求检查用户、密钥、IP、服务和连接。网关使用服务配置的请求头和用户的上游访问令牌，不转发模型密钥或面板 Cookie。

仅向任务提供 `status=connected` 且 `authorization_status` 为 `authorized` 或 `not_required` 的服务。列表和详情读取本地状态，不探测上游或刷新令牌。仅凭 `enabled` 或 `gateway_url` 无法判断连接是否可用。

校验 `gateway_url` 的源与配置的 new-api 公开源一致、路径恰好为 `/mcp/{server_id}`，且不含查询串或片段。新 ID 为 32 位小写十六进制字符串，兼容旧的 8 位小写字母数字 ID。旧的多段地址需要重新获取，已保存的授权继续有效。

由宿主后端的 MCP 客户端协商协议并调用 `tools/list`、`tools/call`。保留协商的协议版本和网关返回的 `Mcp-Session-Id`。会话绑定当前密钥和连接，换钥或暂停后恢复时需重新初始化。

## 嵌入握手与自动登录

联调时先检查 `GET /api/status` 返回的 `data.mcp_enabled` 和 `data.mcp_embed_origins`。收到 `mcp.ready` 只表示 iframe 已加载并等待票据，此时尚未核验用户身份。

1. 宿主顶层页面直接嵌入 `{new-api}/mcp-marketplace?embed=true` 并允许弹窗。双方使用精确的目标源，核验消息来源、发送窗口、消息类型和本次随机数。不得把票据放入 URL、日志、浏览器存储或跨用户缓存。
2. iframe 发送 `{type:"mcp.ready",nonce}`。宿主核验消息后，将原始 `nonce` 交给宿主后端。后端验证当前会话，用用户模型密钥调用签票接口。请求体中的 `origin` 是当前父页面的可信源，`provider_id` 是 new-api 的 Casdoor 提供方 ID，`issuer` 和 `subject` 来自可信配置和已验证的登录身份。只有 `nonce` 来自 iframe。

   ```json
   {
     "origin": "https://www.example.com",
     "nonce": "b372ae35-493a-4f59-a215-f45afa6e73b4",
     "provider_id": 1,
     "issuer": "https://sso.example.com",
     "subject": "<verified sub>"
   }
   ```

3. 宿主将 `{type:"mcp.ticket",nonce,ticket:data.ticket}` 定向发回该 iframe。票据有效 90 秒，在验证时消费一次。iframe 从发送 `mcp.ready` 起等待 20 秒，需在此期间完成握手，包括可能发生的自动登录。
4. iframe 优先复用 new-api 会话。缺少会话时，通过隐藏的子 iframe 尝试一次 Casdoor 授权码登录，仅接受票据对应的已有绑定账号。账号不匹配时不会自动换号或绑定。登录失败时可在独立窗口登录正确账号后重新加载。
5. iframe 使用面板会话向 `POST /api/mcp/embed/verify` 提交 `{origin,nonce,ticket}`，验证通过后才显示市场。后续市场请求携带仅存于 iframe 内存的 `X-MCP-Embed`，值取自 `data.proof`，有效期 10 分钟。到期前 1 分钟，iframe 用新随机数再次发送 `mcp.ready`。宿主须重新核验登录并签发新票据。身份、来源和会话一致才可原地续期，失败或超时则隐藏市场并清除缓存。
6. 宿主退出、换号或登录过期时，发送 `{type:"mcp.logout",nonce}` 并销毁 iframe。iframe 尝试通过 `DELETE /api/mcp/embed` 撤销嵌入凭证。关闭窗口时请求可能无法送达，如需立即跨系统撤销，宿主后端还需联动处理。结束嵌入不会删除已保存的 MCP 授权，也不会停用模型密钥。

## 连接与上游授权

Casdoor 自动登录用于进入市场。每个用户对每个 MCP 服务的上游授权单独保存，由 new-api 市场管理。宿主无需代理管理操作或处理上游 OAuth 回调。

- **首次连接**时，默认 `auto` 模式先协商协议。若匿名协商成功，`authorization_status` 可为 `not_required`。若调用工具时才收到明确的 Bearer 授权挑战，网关会记录挑战并返回 `MCP_AUTHORIZATION_REQUIRED`，用户需回到市场完成首次授权。`oauth` 模式在连接时要求授权，`headers` 和 `none` 模式不启动 OAuth。
- **首次请求的权限**优先取自 Bearer 挑战中的 `scope`，缺失时使用该资源的全部 `scopes_supported`，两者都缺失时省略 `scope`。网关不枚举授权服务器的全部权限，也不核对令牌响应中的 `scope`。即使显示 `authorized`，个别工具仍可能被拒绝。已有授权不会触发增量授权。
- **上游 OAuth 授权**使用授权码和 PKCE S256。嵌入时通过独立窗口授权，由 new-api 在 `/api/mcp/oauth/callback/{server_id}` 处理回调，市场在窗口关闭后重新查询连接状态。
- **暂停连接**会保留凭据，重新开启时复用有效授权。修改名称、描述或超时不影响授权。更改上游 URL、认证模式、请求头或手动配置的 OAuth 客户端会使旧连接需要重新确认。
- 在详情中选择**删除授权**会清除该用户该服务本地保存的访问令牌和刷新令牌，保留服务配置及连接记录。移除市场服务会删除本人的连接，移除个人服务还会删除该服务配置。

## 刷新与错误处理

网关在调用时按需刷新。有刷新令牌时，访问令牌临近到期、已过期或上游明确返回 `401 Bearer invalid_token` 都可触发刷新。并发请求共享刷新结果。刷新响应包含新刷新令牌时替换旧值，省略时沿用旧值。

已有授权遇到普通 401、403、`insufficient_scope`、限流或暂时故障时，网关保留凭据。若刷新返回 `invalid_grant`，或访问令牌已失效且没有刷新令牌，网关保留旧凭据并阻止使用，不会自动拉起授权。

先检查 HTTP 状态。集成接口在 `success=true` 时返回 `data`，业务错误码在顶层 `code`。工具网关生成的 JSON-RPC 错误使用 `error.data.code`。部分请求会在中间件被直接拒绝，响应可能没有 JSON 正文。

| 网关返回 | 宿主处理 |
| --- | --- |
| `401 MCP_UNAUTHORIZED` | 检查调用网关的模型 API Key 是否有效，保留用户的上游授权 |
| `403 MCP_CONNECTION_PAUSED` | 停止调用，等待用户重新开启连接 |
| `403 MCP_AUTHORIZATION_REQUIRED` | 查询 `authorization_status`。`unauthorized` 时引导用户在市场连接。`reauthorize` 时由用户在详情中确认删除旧授权后重新连接 |
| `403 MCP_UPSTREAM_FORBIDDEN` | 上游拒绝本次访问，其他工具可能仍可用，不发起追加授权 |
| `502 MCP_UPSTREAM_FORBIDDEN` | 刷新请求被授权服务器拒绝，检查上游客户端配置，保留现有凭据 |
| `409 MCP_TOKEN_REFRESHED` | 上游拒绝请求后已刷新成功。网关不会重放请求，宿主仅在确认操作可安全重试时再次调用 |
| `503 MCP_REFRESH_PENDING` | 等待其他实例刷新超时，按 `Retry-After` 稍后重试 |
| `404 MCP_SESSION_EXPIRED` | 丢弃旧的 `Mcp-Session-Id`，重新初始化协议会话 |

排障使用响应头 `X-Oneapi-Request-Id`，禁止记录密钥、票据、Cookie、回调查询串或工具参数。
