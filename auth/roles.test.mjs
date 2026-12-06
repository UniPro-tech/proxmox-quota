import assert from "node:assert/strict";
import { test } from "node:test";
import { profileRole } from "./roles.mjs";

test("accepts UniQUE role objects and custom ID strings for a verified subject", () => {
  const access = roles => profileRole({ sub: "same", roles }, "same", "administrator", "member");
  assert.equal(access([{ custom_id: "member" }]), "user");
  assert.equal(access([{ custom_id: "member" }, { custom_id: "administrator" }]), "admin");
  assert.equal(access(["member"]), "user");
  assert.equal(access(["member", "administrator"]), "admin");
  for (const roles of [[], null, ["other"], ["member", ""], ["member", { custom_id: "administrator" }],
    [{ id: "administrator" }], [{ custom_id: "member" }, null], [{ custom_id: "administrator" }, "member"]]) {
    assert.equal(access(roles), null);
  }
  for (const roles of [["administrator"], [{ custom_id: "administrator" }]]) {
    assert.equal(profileRole({ sub: "other", roles }, "same", "administrator", "member"), null);
  }
});
