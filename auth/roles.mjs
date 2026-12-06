export function profileRole(profile, subject, administratorID, userID) {
  if (!profile || profile.sub !== subject || !Array.isArray(profile.roles)) return null;

  // UniQUE can return the custom IDs directly or as role objects.
  const stringIDs = typeof profile.roles[0] === "string";
  const ids = new Set();
  for (const role of profile.roles) {
    const id = stringIDs ? role : role?.custom_id;
    if (typeof id !== "string" || !id.trim()) return null;
    ids.add(id);
  }
  if (ids.has(administratorID)) return "admin";
  if (ids.has(userID)) return "user";
  return null;
}
