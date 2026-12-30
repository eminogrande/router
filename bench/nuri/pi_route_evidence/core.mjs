/**
 * Measurement-only route evidence for the Auto worker attribution report.
 *
 * Pure, dependency-free core. The extension (extension.mjs) wires this into
 * Pi's after_provider_response/turn_end events; this module is also used
 * directly by the unit tests, which drive it offline.
 *
 * Scope and privacy:
 *  - Emits one JSON row per assistant turn, in the exact shape the report
 *    contract (nuri_auto_capture_v1) expects for a `turns[]` entry.
 *  - Reads only event.status, event.headers and message.usage/stopReason/role.
 *    It never reads message content, prompts, tool output or session files.
 *  - Never writes anything: the extension owns the ephemeral output channel.
 */

export const TASK_ENV_TASK = "NURI_ROUTE_EVIDENCE_TASK";
export const TASK_ENV_REVISION = "NURI_ROUTE_EVIDENCE_REVISION";
export const TASK_ENV_OUT = "NURI_ROUTE_EVIDENCE_OUT";
export const TASK_ENV_FD = "NURI_ROUTE_EVIDENCE_FD";
export const TASK_ENV_ROLE = "NURI_ROUTE_EVIDENCE_ROLE";
export const SINGLE_PROCESS_ENV = "NURI_ROUTE_EVIDENCE_SINGLE_PROCESS";
export const SUBAGENT_CHILD_ENV = "PI_SUBAGENT_CHILD";
export const THREAD_ENV = "T3CODE_THREAD_ID";

export const HEADERS = Object.freeze({
  decision: "x-router-decision",
  model: "x-router-model",
  provider: "x-router-provider",
  switch_reason: "x-router-switch-reason",
  fallback_from: "x-router-fallback-from",
});

export const TASK_LABEL_RE = /^[A-Za-z0-9](?:[A-Za-z0-9._/:+@-]*[A-Za-z0-9])?$/;
export const MAX_LABEL = 128;

/** Fields of one emitted turn row, in contract order. No extras are allowed. */
export const ROW_FIELDS = Object.freeze([
  "task_id",
  "submission_revision",
  "turn",
  "status",
  "decision",
  "model",
  "provider",
  "switch_reason",
  "fallback_from",
  "input_tokens",
  "output_tokens",
]);

const COMPLETED_STOP_REASONS = new Set(["stop", "toolUse", "length"]);

/** A marker env counts as set unless it is empty, "0" or "false". */
function envFlag(value) {
  if (typeof value !== "string") return false;
  const trimmed = value.trim().toLowerCase();
  return trimmed !== "" && trimmed !== "0" && trimmed !== "false";
}

export function isLabel(value) {
  return typeof value === "string" && value.length > 0 && value.length <= MAX_LABEL && TASK_LABEL_RE.test(value);
}

export function sanitizeLabel(value) {
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  return isLabel(trimmed) ? trimmed : null;
}

/** Extract only the report-allowlisted router headers from a response. */
export function extractRoute(headers) {
  const route = { decision: null, model: null, provider: null, switch_reason: null, fallback_from: null };
  if (!headers || typeof headers !== "object" || Array.isArray(headers)) return route;
  const lower = new Map();
  for (const [key, value] of Object.entries(headers)) {
    if (typeof key !== "string" || typeof value !== "string") continue;
    const lowerKey = key.toLowerCase();
    if (!lower.has(lowerKey)) lower.set(lowerKey, value);
  }
  for (const [field, header] of Object.entries(HEADERS)) {
    route[field] = sanitizeLabel(lower.get(header));
  }
  return route;
}

export function normalizeStatus(value) {
  return Number.isInteger(value) && value >= 100 && value <= 599 ? value : null;
}

export function usageTokens(message) {
  const usage = message?.usage;
  if (!usage || typeof usage !== "object" || Array.isArray(usage)) {
    return { input_tokens: null, output_tokens: null };
  }
  const input = Number.isSafeInteger(usage.input) && usage.input >= 0 ? usage.input : null;
  const output = Number.isSafeInteger(usage.output) && usage.output >= 0 ? usage.output : null;
  return { input_tokens: input, output_tokens: output };
}

/**
 * Resolve the opt-in configuration.
 *
 * Returns one of:
 *  { configured: false }                         -> untouched (not opt-in), do nothing
 *  { configured: true, enabled: true, ... }      -> use these values
 *  { configured: true, enabled: false, reason }  -> opt-in intent, but fail closed
 */
export function parseConfig(env) {
  const taskId = env?.[TASK_ENV_TASK];
  const revision = env?.[TASK_ENV_REVISION];
  const out = env?.[TASK_ENV_OUT];
  const fdRaw = env?.[TASK_ENV_FD];
  const role = env?.[TASK_ENV_ROLE];
  const configured = [taskId, revision, out, fdRaw, role].some(
    (v) => typeof v === "string" && v.trim() !== "",
  );
  if (!configured) return { configured: false, enabled: false };

  // Any subagent runs of this extension are excluded: the pilot measures one
  // main-worker task, not the subagent fan-out.
  if (env?.X402_PI_SUBAGENT === "1") return { configured: true, enabled: false, reason: "subagent_role" };
  // A child process of a subagent runner inherits the env, so it would write
  // into the main task's channel and collide on the turn index: fail closed.
  if (envFlag(env?.[SUBAGENT_CHILD_ENV])) return { configured: true, enabled: false, reason: "subagent_child" };
  // Inside a threaded orchestrator a nested child thread inherits the env too.
  // Only an explicit single-process opt-in may capture there.
  if (envFlag(env?.[THREAD_ENV]) && !envFlag(env?.[SINGLE_PROCESS_ENV])) {
    return { configured: true, enabled: false, reason: "nested_thread" };
  }
  if (role !== undefined && role !== "" && role !== "main" && role !== "subagent") {
    return { configured: true, enabled: false, reason: "invalid_role" };
  }
  if ((role ?? "main") === "subagent") {
    return { configured: true, enabled: false, reason: "subagent_role" };
  }
  if (!isLabel(taskId) || !isLabel(revision)) {
    return { configured: true, enabled: false, reason: "invalid_task_or_revision" };
  }

  let fd = null;
  let outPath = null;
  const rawFd = typeof fdRaw === "string" ? fdRaw.trim() : "";
  const rawOut = typeof out === "string" ? out.trim() : "";
  if (rawFd !== "") {
    if (!/^[3-9][0-9]?$/.test(rawFd)) return { configured: true, enabled: false, reason: "invalid_fd" };
    const n = Number(rawFd);
    if (!Number.isInteger(n) || n < 3 || n > 64) return { configured: true, enabled: false, reason: "invalid_fd" };
    fd = n;
  } else if (rawOut !== "") {
    outPath = rawOut;
  } else {
    return { configured: true, enabled: false, reason: "missing_output" };
  }
  return { configured: true, enabled: true, taskId, revision, fd, out: outPath };
}

/**
 * State machine that produces contract turn rows.
 *
 * Usage:
 *   const recorder = createRecorder({ taskId, revision, emit });
 *   pi.on("turn_start", () => recorder.onTurnStart());
 *   pi.on("after_provider_response", (e) => recorder.onProviderResponse(e));
 *   pi.on("turn_end", (e) => recorder.onTurnEnd(e));
 */
export function createRecorder({ taskId, revision, emit }) {
  if (typeof taskId !== "string" || typeof revision !== "string" || typeof emit !== "function") {
    throw new TypeError("createRecorder({ taskId, revision, emit }) requires all three args");
  }
  let active = false;
  let responses = [];
  let turn = 0;

  const reset = () => {
    active = false;
    responses = [];
  };

  return {
    onTurnStart() {
      active = true;
      responses = [];
    },

    onProviderResponse(event) {
      if (!active || !event || typeof event !== "object") return;
      responses.push({ status: normalizeStatus(event.status), ...extractRoute(event.headers) });
    },

    onTurnEnd(event) {
      const message = event?.message;
      if (!message || message.role !== "assistant") {
        reset(); // not a turn that counts; never leave stale state behind
        return;
      }
      const current = responses;
      reset();
      const row = buildRow(taskId, revision, turn++, current, message);
      emit(row);
    },

    reset,
  };
}

function buildRow(taskId, revision, turnIndex, responses, message) {
  const completionOk = COMPLETED_STOP_REASONS.has(message.stopReason);

  let status = null;
  let chosen = null;
  if (responses.length > 0) {
    const ok = responses.filter((r) => r.status !== null && r.status >= 200 && r.status < 300);
    const failed = responses.filter((r) => r.status !== null && !(r.status >= 200 && r.status < 300));
    const invalid = responses.filter((r) => r.status === null);
    if (ok.length === 0) {
      // Never saw a 2xx: keep the real non-2xx status so the report can show
      // the failure, or null when no readable status was observed at all.
      const lastFailed = failed[failed.length - 1];
      status = lastFailed ? lastFailed.status : null;
      chosen = responses[responses.length - 1];
    } else if (failed.length > 0 || invalid.length > 0 || ok.length > 1) {
      // A retry, an unreadable status or more than one 2xx in the same turn
      // (for example a re-request after a stream error): a 2xx is not proof of
      // clean delivery, so the turn is unknown.
      status = null;
      chosen = ok[ok.length - 1];
    } else {
      // Every attempt was a clean 2xx, and only a completed turn keeps it:
      // HTTP evidence alone never proves the turn finished.
      status = completionOk ? ok[ok.length - 1].status : null;
      chosen = responses[responses.length - 1];
    }
  }

  const { input_tokens, output_tokens } = usageTokens(message);
  return {
    task_id: taskId,
    submission_revision: revision,
    turn: turnIndex,
    status,
    decision: chosen?.decision ?? null,
    model: chosen?.model ?? null,
    provider: chosen?.provider ?? null,
    switch_reason: chosen?.switch_reason ?? null,
    fallback_from: chosen?.fallback_from ?? null,
    input_tokens,
    output_tokens,
  };
}
