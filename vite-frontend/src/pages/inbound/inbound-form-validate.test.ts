import test from "node:test";
import assert from "node:assert/strict";

import { emptyForm } from "./presets.ts";
import {
  validateInboundForm,
  type InboundFormValidateInput,
} from "./inbound-form-validate.ts";

function base(overrides: Record<string, unknown> = {}): InboundFormValidateInput {
  return {
    form: { ...emptyForm(null, "1"), name: "test-in", ...overrides },
    installedKernel: true,
    shareV4: true,
    shareV6: true,
    certMode: "self",
    isEdit: false,
  };
}

test("validateInboundForm accepts a minimal valid form", () => {
  assert.equal(validateInboundForm(base()), null);
});

test("validateInboundForm requires node, kernel and name", () => {
  assert.equal(validateInboundForm(base({ nodeId: "" })), "请选择节点");
  assert.equal(
    validateInboundForm({ ...base(), installedKernel: false }),
    "该节点还没有安装所选内核",
  );
  assert.equal(validateInboundForm(base({ name: "" })), "请输入名称");
  assert.equal(
    validateInboundForm(base({ name: "x".repeat(101) })),
    "名称不能超过 100 个字符",
  );
});

test("validateInboundForm checks the port range", () => {
  assert.equal(validateInboundForm(base({ port: "0" })), "端口必须在 1-65535 之间");
  assert.equal(validateInboundForm(base({ port: "65536" })), "端口必须在 1-65535 之间");
  assert.equal(validateInboundForm(base({ port: "abc" })), "端口必须在 1-65535 之间");
  assert.equal(validateInboundForm(base({ port: "443" })), null);
  assert.equal(validateInboundForm(base({ port: "" })), null);
});

test("validateInboundForm checks the Mieru MTU range (AUD-17)", () => {
  const mieru = { protocol: "mieru" };
  assert.equal(
    validateInboundForm(base({ ...mieru, mieruMtu: "1279" })),
    "MTU 必须为 1280-1500 的整数（仅 UDP 生效），留空为默认 1400",
  );
  assert.equal(
    validateInboundForm(base({ ...mieru, mieruMtu: "1501" })),
    "MTU 必须为 1280-1500 的整数（仅 UDP 生效），留空为默认 1400",
  );
  assert.equal(
    validateInboundForm(base({ ...mieru, mieruMtu: "oops" })),
    "MTU 必须为 1280-1500 的整数（仅 UDP 生效），留空为默认 1400",
  );
  assert.equal(validateInboundForm(base({ ...mieru, mieruMtu: "1280" })), null);
  assert.equal(validateInboundForm(base({ ...mieru, mieruMtu: "1500" })), null);
  assert.equal(validateInboundForm(base({ ...mieru, mieruMtu: "" })), null);
  // Non-Mieru protocols ignore the field.
  assert.equal(validateInboundForm(base({ protocol: "vless", mieruMtu: "1" })), null);
});

test("validateInboundForm checks connIdleSeconds and extra JSON", () => {
  assert.equal(
    validateInboundForm(base({ connIdleSeconds: "86401" })),
    "空闲超时须为 -1（不限）、0（默认）或 1–86400 秒的整数，留空或填 0 为默认 300 秒",
  );
  assert.equal(validateInboundForm(base({ connIdleSeconds: "-1" })), null);
  assert.equal(validateInboundForm(base({ extra: "{bad" })), "高级配置不是合法的 JSON");
  assert.equal(validateInboundForm(base({ extra: "[1]" })), "高级配置必须是 JSON 对象");
  assert.equal(validateInboundForm(base({ extra: '{"a":1}' })), null);
});

test("validateInboundForm requires an SNI for TLS except optional protocols", () => {
  assert.equal(
    validateInboundForm(base({ securityType: "tls", sni: "" })),
    "TLS 需要填写域名",
  );
  assert.equal(
    validateInboundForm(base({ securityType: "tls", sni: "", protocol: "hysteria2" })),
    null,
  );
});

test("validateInboundForm rejects a hysteria2 hopping range containing the port", () => {
  assert.equal(
    validateInboundForm(base({ protocol: "hysteria2", port: "25000", portHopping: "20000-30000" })),
    "端口跳跃范围不能包含入站端口本身",
  );
  assert.equal(
    validateInboundForm(base({ protocol: "hysteria2", port: "443", portHopping: "20000-30000" })),
    null,
  );
});
