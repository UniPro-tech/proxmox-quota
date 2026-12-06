import { createFileRoute } from '@tanstack/react-router'
import { forwardAdmin } from '../../../lib/admin.server'

export const Route = createFileRoute('/api/admin/$')({
  server: { handlers: {
    GET: ({ request, params }) => forwardAdmin(request, params._splat ?? ''),
    POST: ({ request, params }) => forwardAdmin(request, params._splat ?? ''),
    PUT: ({ request, params }) => forwardAdmin(request, params._splat ?? ''),
    DELETE: ({ request, params }) => forwardAdmin(request, params._splat ?? ''),
  } },
})
