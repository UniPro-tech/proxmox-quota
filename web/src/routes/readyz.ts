import { createFileRoute } from '@tanstack/react-router'
import { authRuntime } from '../lib/auth.server'

export const Route = createFileRoute('/readyz')({
  server: { handlers: {
    GET: async () => {
      try {
        await authRuntime().db.query('SELECT 1 FROM "session" LIMIT 1')
        return new Response(null, { status: 204 })
      } catch {
        return new Response(null, { status: 503 })
      }
    },
  } },
})
