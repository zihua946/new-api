// Test-only cross-origin host. Only the new-api origin receives dashboard JWTs.
// Never expose the provisioning token, model keys or OAuth identity to the host.
import { readFileSync } from 'node:fs'
import { createServer, request } from 'node:http'
import { randomBytes } from 'node:crypto'

function origin(name) {
  const value = process.env[name]
  const parsed = new URL(value)
  if (parsed.protocol !== 'https:' || parsed.origin !== value) throw Error(name)
  return value
}
const host = origin('PREVIEW_ORIGIN')
const api = origin('NEW_API_ORIGIN')
const issuer = origin('CASDOOR_ISSUER')
const provider = Number(process.env.PROVIDER_ID)
if (host === api || !Number.isSafeInteger(provider) || provider < 1) throw Error('Config')
const credential = readFileSync(process.env.CREDENTIALS_DIRECTORY + '/provision', 'utf8').trim()
const page = readFileSync(new URL('host.html', import.meta.url), 'utf8')
const bridge = readFileSync(new URL('bridge.html', import.meta.url), 'utf8')

// The two integration APIs reject browser metadata. Use a separate, fixed
// loopback request and never forward the browser's headers or cookies.
function call(path, auth, body) {
  return new Promise((resolve, reject) => {
    const req = request({
      hostname: '127.0.0.1', port: Number(process.env.NEW_API_PORT), path,
      method: body ? 'POST' : 'GET',
      headers: { Authorization: auth, 'Content-Type': 'application/json' },
      signal: AbortSignal.timeout(4500)
    }, res => {
      let buf = ''
      res.setEncoding('utf8')
      res.on('data', chunk => {
        buf += chunk
        if (buf.length > 65536) res.destroy(Error('size'))
      })
      res.on('error', reject)
      res.on('end', () => {
        try {
          const payload = JSON.parse(buf)
          if (res.statusCode !== 200 || payload.success !== true) return reject(res.statusCode)
          resolve(payload.data)
        } catch { reject(502) }
      })
    })
    req.on('error', reject)
    req.end(body && JSON.stringify(body))
  })
}

async function sign(req, res) {
  const fail = code => res.writeHead(code).end()
  if (req.headers.origin !== api || req.headers['sec-fetch-site'] !== 'same-origin' ||
      req.headers['content-type'] !== 'application/json') return fail(403)
  const auth = req.headers.authorization || ''
  if (!/^Bearer [\w-]+\.[\w-]+\.[\w-]+$/.test(auth)) return fail(401)
  let text = ''
  for await (const chunk of req) {
    text += chunk
    if (text.length > 160) return fail(413)
  }
  let parsed
  try { parsed = JSON.parse(text) } catch { return fail(400) }
  const nonce = parsed?.nonce
  if (typeof nonce !== 'string' || Object.keys(parsed).length !== 1 ||
      !/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(nonce)) return fail(400)

  // Both requests authenticate the same browser session. Never accept a
  // subject, user id or provider from a message sent by the embedding page.
  const [user, bindings] = await Promise.all([
    call('/api/user/self', auth), call('/api/user/oauth/bindings', auth)
  ]).catch(() => [])
  if (!user?.id || !Array.isArray(bindings)) return fail(401)
  const matches = bindings.filter(b => b.provider_id === provider && b.provider_slug === 'casdoor')
  if (matches.length !== 1 || !matches[0].provider_user_id) return fail(403)
  const identity = { provider_id: provider, issuer, subject: matches[0].provider_user_id }
  const model = await call('/api/integrations/model-credentials', 'Bearer ' + credential, identity)
  if (model.user_id !== user.id || !model.key) return fail(403)
  const result = await call('/api/integrations/mcp/embed-ticket', 'Bearer ' + model.key,
    { ...identity, nonce, origin: host })
  if (!/^[\w-]{43}$/.test(result.ticket)) return fail(502)
  res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify({ ticket: result.ticket }))
}

createServer({ requestTimeout: 8000, headersTimeout: 5000 }, (req, res) => {
  res.setHeader('Cache-Control', 'private, no-store')
  res.setHeader('Referrer-Policy', 'no-referrer')
  res.setHeader('X-Content-Type-Options', 'nosniff')
  const site = 'https://' + req.headers.host
  if (site === api && req.url === '/mcp-preview/ticket' && req.method === 'POST') {
    return void sign(req, res).catch(() => res.writeHead(502).end())
  }
  const isHost = site === host && req.url === '/mcp-preview/'
  const isBridge = site === api && req.url === '/mcp-preview/bridge'
  if (req.method !== 'GET' || (!isHost && !isBridge)) return res.writeHead(404).end()
  const nonce = randomBytes(18).toString('base64')
  const frames = isHost ? 'frame-src ' + api + '; frame-ancestors \'none\'' : 'frame-ancestors ' + host
  const html = (isHost ? page : bridge).replaceAll('HOST_ORIGIN', host)
    .replaceAll('API_ORIGIN', api).replaceAll('CSP_NONCE', nonce)
  res.writeHead(200, {
    'Content-Type': 'text/html; charset=utf-8',
    'Content-Security-Policy': "default-src 'none'; base-uri 'none'; form-action 'none'; connect-src 'self'; script-src 'nonce-" + nonce + "'; style-src 'nonce-" + nonce + "'; " + frames
  }).end(html)
}).listen(Number(process.env.PORT), '127.0.0.1')
