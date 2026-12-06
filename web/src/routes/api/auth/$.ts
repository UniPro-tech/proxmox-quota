import { createFileRoute } from '@tanstack/react-router'
import { handleAuth } from '../../../lib/auth.server'

export const Route = createFileRoute('/api/auth/$')({
  server: { handlers: {
    GET: ({ request, params }) => handleAuth(request, params._splat ?? ''),
    POST: ({ request, params }) => handleAuth(request, params._splat ?? ''),
  } },
})
