export const maxSessionSeconds = 8 * 60 * 60

export function sessionDeadline(createdAt: Date, expiresAt: Date, now: number): number | null {
  const issued = createdAt.getTime()
  const deadline = Math.min(expiresAt.getTime(), issued + maxSessionSeconds * 1000)
  return Number.isFinite(deadline) && issued <= now && now < deadline ? deadline : null
}

export function validPointer(pointer: string) {
  return pointer.startsWith('/') && !/~(?![01])/.test(pointer)
}

export function hasRole(profile: unknown, pointer: string, role: string) {
  if (!role || !validPointer(pointer)) return false

  let value = profile
  for (const part of pointer.slice(1).split('/')) {
    const field = part.replaceAll('~1', '/').replaceAll('~0', '~')
    if (typeof value !== 'object' || value === null || !Object.hasOwn(value, field)) return false
    value = (value as Record<string, unknown>)[field]
  }

  if (typeof value === 'string') return value === role
  return Array.isArray(value) && value.every((item) => typeof item === 'string') && value.includes(role)
}
