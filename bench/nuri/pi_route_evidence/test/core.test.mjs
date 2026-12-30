/**
 * Offline unit tests for the measurement-only route evidence adapter.
 *
 * Synthetic in-code events only: no network, no live inference, no prompts,
 * answers or credentials. Run:
 *   node --test bench/nuri/pi_route_evidence/test/
 */

import assert from "node:assert/strict";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { after, describe, it } from "node:test";

import routeEvidenceExtension from "../extension.mjs";
import {
  HEADERS,
  ROW_FIELDS,
  createRecorder,
  extractRoute,
  isLabel,
  parseConfig,
  sanitizeLabel,
} from "../core.mjs";

const TASK = "t-434-pilot";
const REVISION = "r1";

function assistant(overrides = {}) {
  return {
    role: "assistant",
    stopReason: "stop",
    usage: { input: 3000, output: 400, cacheRead: 10, cacheWrite: 0, totalTokens: 3400 },
    content: [{ type: "text", text: "SECRET-ANSWER-BODY" }],
    ...overrides,
  };
}

function response(status, headers = {}) {
  return { type: "after_provider_response", status, headers };
}

function okHeaders(overrides = {}) {
  return {
    [HEADERS.decision]: "route_selection",
    [HEADERS.model]: "m-a",
    [HEADERS.provider]: "prov-a",
    ...overrides,
  };
}

function recorder() {
  const rows = [];
  const rec = createRecorder({ taskId: TASK, revision: REVISION, emit: (row) => rows.push(row) });
  return { rows, rec };
}

describe("allowlist and redaction", () => {
  it("emits exactly the contract turn fields", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onTurnEnd({ message: assistant() });
    assert.deepEqual(Object.keys(rows[0]), [...ROW_FIELDS]);
    assert.deepEqual(rows[0], {
      task_id: TASK,
      submission_revision: REVISION,
      turn: 0,
      status: 200,
      decision: "route_selection",
      model: "m-a",
      provider: "prov-a",
      switch_reason: null,
      fallback_from: null,
      input_tokens: 3000,
      output_tokens: 400,
    });
  });

  it("never emits other headers or message content", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(
      response(
        200,
        okHeaders({
          authorization: "Bearer NEVER-EMIT-HEADER-VALUE",
          "set-cookie": "session=NEVER-EMIT-COOKIE",
          "x-router-context-window": "200000",
          "x-router-cost-usd": "0.03",
          "x-router-fallback-attempt": "1",
        }),
      ),
    );
    rec.onTurnEnd({ message: assistant({ content: [{ type: "text", text: "SECRET-ANSWER-BODY" }] }) });
    const serialized = JSON.stringify(rows[0]);
    for (const forbidden of [
      "NEVER-EMIT-HEADER-VALUE",
      "NEVER-EMIT-COOKIE",
      "SECRET-ANSWER-BODY",
      "context-window",
      "cost",
      "fallback-attempt",
      "authorization",
      "content",
    ]) {
      assert.ok(!serialized.includes(forbidden), `emitted row leaked ${forbidden}`);
    }
  });

  it("drops header values that are not contract labels", () => {
    assert.equal(sanitizeLabel(" m-a "), "m-a");
    assert.equal(sanitizeLabel("m a"), null);
    assert.equal(sanitizeLabel("line\nbreak"), null);
    assert.equal(sanitizeLabel("<script>"), null);
    assert.equal(sanitizeLabel("x".repeat(129)), null);
    assert.equal(sanitizeLabel(""), null);
    assert.equal(sanitizeLabel(undefined), null);
    assert.equal(sanitizeLabel(42), null);
    assert.ok(isLabel("402-router/auto"));
  });

  it("reads allowlisted headers case-insensitively and ignores junk shapes", () => {
    const route = extractRoute({
      "X-Router-Model": "m-b",
      "X-ROUTER-PROVIDER": "prov-b",
      [HEADERS.switch_reason]: "fallback",
      [HEADERS.fallback_from]: "prov-a",
      "x-router-model": "ignored-duplicate",
      [HEADERS.decision]: 12,
    });
    assert.deepEqual(route, {
      decision: null,
      model: "m-b",
      provider: "prov-b",
      switch_reason: "fallback",
      fallback_from: "prov-a",
    });
    assert.deepEqual(extractRoute(undefined), {
      decision: null,
      model: null,
      provider: null,
      switch_reason: null,
      fallback_from: null,
    });
    assert.deepEqual(extractRoute(["not", "an", "object"]).model, null);
  });
});

describe("status, retry and unknown outcomes", () => {
  it("records a failed HTTP status as failed", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(503, { [HEADERS.model]: "m-a", [HEADERS.provider]: "prov-a" }));
    rec.onTurnEnd({ message: assistant({ stopReason: "error", usage: undefined }) });
    assert.equal(rows[0].status, 503);
    assert.equal(rows[0].model, "m-a");
    assert.deepEqual([rows[0].input_tokens, rows[0].output_tokens], [null, null]);
  });

  it("treats a 2xx after a failed attempt as unknown, never as served", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(503, { [HEADERS.model]: "m-old", [HEADERS.provider]: "prov-old" }));
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onTurnEnd({ message: assistant() });
    assert.equal(rows[0].status, null);
    assert.equal(rows[0].model, "m-a");
  });

  it("treats an unreadable status alongside a 2xx as unknown", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response("200", okHeaders()));
    rec.onProviderResponse(response(200, okHeaders({ [HEADERS.model]: "m-b" })));
    rec.onTurnEnd({ message: assistant() });
    assert.equal(rows[0].status, null);
    assert.equal(rows[0].model, "m-b");
  });

  it("treats more than one 2xx in a turn as unknown, never as served", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onProviderResponse(response(200, okHeaders({ [HEADERS.model]: "m-b", [HEADERS.provider]: "prov-b" })));
    rec.onTurnEnd({ message: assistant() });
    assert.equal(rows[0].status, null);
    assert.equal(rows[0].model, "m-b");
  });

  it("treats a 2xx that never completed the turn as unknown", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onTurnEnd({ message: assistant({ stopReason: "error" }) });
    assert.equal(rows[0].status, null);
  });

  it("records missing router headers without inventing a route", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(200, {}));
    rec.onTurnEnd({ message: assistant() });
    assert.deepEqual(
      { status: rows[0].status, model: rows[0].model, provider: rows[0].provider, decision: rows[0].decision },
      { status: 200, model: null, provider: null, decision: null },
    );
  });

  it("records a turn with no provider response as unknown", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onTurnEnd({ message: assistant() });
    assert.equal(rows[0].status, null);
    assert.equal(rows[0].model, null);
  });

  it("ignores provider responses outside a turn", () => {
    const { rows, rec } = recorder();
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onTurnStart();
    rec.onTurnEnd({ message: assistant() });
    assert.equal(rows.length, 1);
    assert.equal(rows[0].status, null);
  });

  it("only trusts integer, non-negative usage", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onTurnEnd({ message: assistant({ usage: { input: -1, output: 1.5 } }) });
    assert.deepEqual([rows[0].input_tokens, rows[0].output_tokens], [null, null]);
  });

  it("numbers assistant turns contiguously across runs", () => {
    const { rows, rec } = recorder();
    for (let i = 0; i < 3; i += 1) {
      rec.onTurnStart();
      rec.onProviderResponse(response(200, okHeaders()));
      rec.onTurnEnd({ message: assistant() });
    }
    assert.deepEqual(rows.map((r) => r.turn), [0, 1, 2]);
  });
});

describe("role", () => {
  it("ignores turns that are not assistant turns and clears stale responses", () => {
    const { rows, rec } = recorder();
    rec.onTurnStart();
    rec.onProviderResponse(response(200, okHeaders()));
    rec.onTurnEnd({ message: { role: "user", content: [{ type: "text", text: "SECRET-PROMPT-BODY" }] } });
    rec.onTurnStart();
    rec.onTurnEnd({ message: assistant() });
    assert.equal(rows.length, 1);
    assert.equal(rows[0].turn, 0);
    assert.equal(rows[0].status, null);
    assert.equal(JSON.stringify(rows).includes("SECRET-PROMPT-BODY"), false);
  });

  it("fails closed for a subagent process", () => {
    const base = {
      NURI_ROUTE_EVIDENCE_TASK: TASK,
      NURI_ROUTE_EVIDENCE_REVISION: REVISION,
      NURI_ROUTE_EVIDENCE_OUT: "/tmp/never-used",
    };
    assert.equal(parseConfig({ ...base, X402_PI_SUBAGENT: "1" }).enabled, false);
    assert.equal(parseConfig({ ...base, X402_PI_SUBAGENT: "1" }).reason, "subagent_role");
    assert.equal(parseConfig({ ...base, NURI_ROUTE_EVIDENCE_ROLE: "subagent" }).enabled, false);
    assert.equal(parseConfig(base).enabled, true);
  });

  it("fails closed for a subagent child process", () => {
    const base = {
      NURI_ROUTE_EVIDENCE_TASK: TASK,
      NURI_ROUTE_EVIDENCE_REVISION: REVISION,
      NURI_ROUTE_EVIDENCE_OUT: "/tmp/never-used",
    };
    assert.equal(parseConfig({ ...base, PI_SUBAGENT_CHILD: "1" }).enabled, false);
    assert.equal(parseConfig({ ...base, PI_SUBAGENT_CHILD: "1" }).reason, "subagent_child");
    assert.equal(
      parseConfig({ ...base, PI_SUBAGENT_CHILD: "1", NURI_ROUTE_EVIDENCE_SINGLE_PROCESS: "1" }).enabled,
      false,
    );
  });

  it("fails closed inside a nested thread unless the single-process opt-in is explicit", () => {
    const base = {
      NURI_ROUTE_EVIDENCE_TASK: TASK,
      NURI_ROUTE_EVIDENCE_REVISION: REVISION,
      NURI_ROUTE_EVIDENCE_OUT: "/tmp/never-used",
    };
    assert.equal(parseConfig({ ...base, T3CODE_THREAD_ID: "mcp:launch:abc" }).enabled, false);
    assert.equal(parseConfig({ ...base, T3CODE_THREAD_ID: "mcp:launch:abc" }).reason, "nested_thread");
    assert.equal(
      parseConfig({ ...base, T3CODE_THREAD_ID: "mcp:launch:abc", NURI_ROUTE_EVIDENCE_SINGLE_PROCESS: "1" }).enabled,
      true,
    );
    // The documented single-process `pi -e` pilot has no thread marker: it stays enabled.
    assert.equal(parseConfig(base).enabled, true);
  });
});

describe("opt-in configuration", () => {
  it("is inert unless opted in", () => {
    assert.deepEqual(parseConfig({}), { configured: false, enabled: false });
  });

  it("fails closed on invalid task key, revision or channel", () => {
    const base = {
      NURI_ROUTE_EVIDENCE_TASK: TASK,
      NURI_ROUTE_EVIDENCE_REVISION: REVISION,
      NURI_ROUTE_EVIDENCE_OUT: "/tmp/out",
    };
    assert.equal(parseConfig({ ...base, NURI_ROUTE_EVIDENCE_TASK: "has space" }).reason, "invalid_task_or_revision");
    assert.equal(parseConfig({ ...base, NURI_ROUTE_EVIDENCE_REVISION: "" }).reason, "invalid_task_or_revision");
    assert.equal(parseConfig({ ...base, NURI_ROUTE_EVIDENCE_OUT: undefined }).reason, "missing_output");
    assert.equal(parseConfig({ ...base, NURI_ROUTE_EVIDENCE_FD: "1" }).reason, "invalid_fd");
    assert.equal(parseConfig({ ...base, NURI_ROUTE_EVIDENCE_ROLE: "worker" }).reason, "invalid_role");
  });

  it("accepts a caller-owned fd as the output channel", () => {
    const config = parseConfig({
      NURI_ROUTE_EVIDENCE_TASK: TASK,
      NURI_ROUTE_EVIDENCE_REVISION: REVISION,
      NURI_ROUTE_EVIDENCE_FD: "3",
    });
    assert.equal(config.enabled, true);
    assert.equal(config.fd, 3);
  });
});

describe("extension wiring", () => {
  const envKeys = [
    "NURI_ROUTE_EVIDENCE_TASK",
    "NURI_ROUTE_EVIDENCE_REVISION",
    "NURI_ROUTE_EVIDENCE_OUT",
    "NURI_ROUTE_EVIDENCE_FD",
    "NURI_ROUTE_EVIDENCE_ROLE",
    "NURI_ROUTE_EVIDENCE_SINGLE_PROCESS",
    "X402_PI_SUBAGENT",
    "PI_SUBAGENT_CHILD",
    "T3CODE_THREAD_ID",
  ];
  const saved = new Map(envKeys.map((k) => [k, process.env[k]]));
  const restore = () => {
    for (const [k, v] of saved) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  };
  after(restore);

  function fakePi() {
    const handlers = new Map();
    return { handlers, on: (event, handler) => handlers.set(event, handler) };
  }

  it("registers nothing when not opted in", () => {
    for (const k of envKeys) delete process.env[k];
    const pi = fakePi();
    routeEvidenceExtension(pi);
    assert.equal(pi.handlers.size, 0);
  });

  it("registers nothing inside a nested thread or a subagent child", () => {
    for (const k of envKeys) delete process.env[k];
    process.env.NURI_ROUTE_EVIDENCE_TASK = TASK;
    process.env.NURI_ROUTE_EVIDENCE_REVISION = REVISION;
    process.env.NURI_ROUTE_EVIDENCE_OUT = "/tmp/never-used";
    try {
      process.env.T3CODE_THREAD_ID = "mcp:launch:abc";
      const nested = fakePi();
      routeEvidenceExtension(nested);
      assert.equal(nested.handlers.size, 0);

      delete process.env.T3CODE_THREAD_ID;
      process.env.PI_SUBAGENT_CHILD = "1";
      const child = fakePi();
      routeEvidenceExtension(child);
      assert.equal(child.handlers.size, 0);
    } finally {
      restore();
    }
  });

  it("writes one content-free JSON line per assistant turn to the caller's file", () => {
    const dir = fs.mkdtempSync(path.join(os.tmpdir(), "pi-route-evidence-"));
    const out = path.join(dir, "turns.jsonl");
    process.env.NURI_ROUTE_EVIDENCE_TASK = TASK;
    process.env.NURI_ROUTE_EVIDENCE_REVISION = REVISION;
    process.env.NURI_ROUTE_EVIDENCE_OUT = out;
    delete process.env.NURI_ROUTE_EVIDENCE_FD;
    delete process.env.NURI_ROUTE_EVIDENCE_ROLE;
    delete process.env.X402_PI_SUBAGENT;
    delete process.env.PI_SUBAGENT_CHILD;
    delete process.env.T3CODE_THREAD_ID;
    delete process.env.NURI_ROUTE_EVIDENCE_SINGLE_PROCESS;
    try {
      const pi = fakePi();
      routeEvidenceExtension(pi);
      assert.deepEqual([...pi.handlers.keys()].sort(), [
        "after_provider_response",
        "session_shutdown",
        "turn_end",
        "turn_start",
      ]);
      pi.handlers.get("turn_start")();
      pi.handlers.get("after_provider_response")(response(200, okHeaders()));
      pi.handlers.get("turn_end")({ message: assistant() });
      pi.handlers.get("turn_start")();
      pi.handlers.get("after_provider_response")(response(503, {}));
      pi.handlers.get("turn_end")({ message: assistant({ stopReason: "error" }) });
      pi.handlers.get("session_shutdown")();

      const rows = fs.readFileSync(out, "utf8").trim().split("\n").map((line) => JSON.parse(line));
      assert.equal(rows.length, 2);
      assert.deepEqual(rows.map((r) => [r.turn, r.status]), [[0, 200], [1, 503]]);
      assert.ok(fs.readFileSync(out, "utf8").indexOf("SECRET-ANSWER-BODY") === -1);
    } finally {
      fs.rmSync(dir, { recursive: true, force: true });
      restore();
    }
  });
});
