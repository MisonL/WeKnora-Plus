import assert from 'node:assert/strict'
import { once } from 'node:events'
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises'
import { createServer as createHttpServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import test from 'node:test'
import { createServer, preview } from 'vite'

// The backend rejects a cookie-authenticated unsafe request whose Origin does
// not match the request Host (sessioncookie.SameOriginRequest). If the
// dev/preview proxy rewrites Host to the upstream address (changeOrigin:true),
// the browser's Origin and the Host the backend sees describe two different
// origins and every login becomes a 403. These tests pin the transport
// contract end to end: the gateway forwards the Host the browser addressed.
for (const mode of ['dev', 'preview'] as const) {
  test(`Vite ${mode} proxy keeps the browser Host on /api and /files`, { timeout: 60_000 }, async () => {
    let seenHost = ''
    let seenOrigin = ''
    const upstream = createHttpServer((req, res) => {
      seenHost = req.headers.host ?? ''
      seenOrigin = req.headers.origin ?? ''
      res.writeHead(200, { 'Content-Type': 'application/json' }).end('{"success":true}')
    })
    upstream.listen(0, '127.0.0.1')
    await once(upstream, 'listening')
    const root = await mkdtemp(join(tmpdir(), 'weknora-host-proxy-'))
    const previousTarget = process.env.VITE_DEV_PROXY_TARGET
    process.env.VITE_DEV_PROXY_TARGET = `http://127.0.0.1:${(upstream.address() as AddressInfo).port}`
    let closeGateway: (() => Promise<void>) | undefined
    try {
      await mkdir(join(root, 'dist'))
      await writeFile(join(root, 'index.html'), 'main SPA')
      await writeFile(join(root, 'dist/index.html'), 'main SPA')
      const config = {
        configFile: fileURLToPath(new URL('./vite.config.ts', import.meta.url)),
        root,
        logLevel: 'silent' as const,
      }
      let port: number
      if (mode === 'dev') {
        const gateway = await createServer({
          ...config,
          server: { host: '127.0.0.1', port: 0, watch: null },
          optimizeDeps: { noDiscovery: true, include: [] },
        })
        closeGateway = () => gateway.close()
        await gateway.listen()
        port = (gateway.httpServer!.address() as AddressInfo).port
      } else {
        const gateway = await preview({ ...config, preview: { host: '127.0.0.1', port: 0 } })
        closeGateway = () => new Promise<void>((resolve, reject) => {
          gateway.httpServer.close((error) => error ? reject(error) : resolve())
          gateway.httpServer.closeAllConnections()
        })
        port = (gateway.httpServer.address() as AddressInfo).port
      }
      const gatewayHost = `127.0.0.1:${port}`
      const origin = `http://${gatewayHost}`

      // The login POST is the request the same-origin check guards.
      const login = await fetch(`${origin}/api/v1/auth/login`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Origin: origin },
        body: '{"email":"probe@example.com","password":"probe-password"}',
        signal: AbortSignal.timeout(5000),
      })
      assert.equal(login.status, 200, `login response: ${await login.text()}`)
      assert.equal(seenHost, gatewayHost, 'the proxy must not rewrite Host to the upstream address')
      assert.equal(seenOrigin, origin)

      const file = await fetch(`${origin}/files?file_path=probe.txt`, {
        headers: { Origin: origin },
        signal: AbortSignal.timeout(5000),
      })
      assert.equal(file.status, 200, `files response: ${await file.text()}`)
      assert.equal(seenHost, gatewayHost)
    } finally {
      await closeGateway?.()
      upstream.closeAllConnections()
      await new Promise<void>((resolve) => upstream.close(() => resolve()))
      if (previousTarget === undefined) delete process.env.VITE_DEV_PROXY_TARGET
      else process.env.VITE_DEV_PROXY_TARGET = previousTarget
      await rm(root, { recursive: true, force: true })
    }
  })
}
