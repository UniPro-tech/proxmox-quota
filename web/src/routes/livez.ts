import { createFileRoute } from '@tanstack/react-router'

export const Route = createFileRoute('/livez')({
  server: { handlers: { GET: () => new Response(null, { status: 204 }) } },
})
