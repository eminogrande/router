/**
 * Standalone, opt-in, measurement-only Pi extension.
 *
 * Load it explicitly in one pilot worker process, e.g.
 *   NURI_ROUTE_EVIDENCE_TASK="t-434-pilot" NURI_ROUTE_EVIDENCE_REVISION="r1" \
 *   NURI_ROUTE_EVIDENCE_OUT="$(mktemp)" \
 *   pi -e ./bench/nuri/pi_route_evidence/extension.mjs ...
 *
 * It emits one content-free turn row (nuri_auto_capture_v1 turns[] shape) per
 * assistant turn to the caller-owned output. It never appends to a Pi session,
 * writes a session log or dumps headers; it never reads prompt or answer
 * content. When the opt-in env is not configured it registers no handlers and
 * does nothing.
 */

import * as fs from "node:fs";
import { createRecorder, parseConfig } from "./core.mjs";

function stderrLine(message) {
  try {
    process.stderr.write(`[pi-route-evidence] ${message}\n`);
  } catch {
    /* stderr is best-effort; never let it crash the worker */
  }
}

export function routeEvidenceExtension(pi) {
  const config = parseConfig(process.env);
  if (!config.configured) return;

  if (!config.enabled) {
    // Never echo the raw env values; only the reason is safe (static string).
    stderrLine(`disabled: ${config.reason}`);
    return;
  }

  let fd = null;
  let ownsFd = false;
  if (config.fd !== null) {
    fd = config.fd;
  } else {
    try {
      fd = fs.openSync(config.out, "a");
      ownsFd = true;
    } catch {
      stderrLine("disabled: output is not writable");
      return;
    }
  }

  const recorder = createRecorder({
    taskId: config.taskId,
    revision: config.revision,
    emit: (row) => {
      try {
        fs.writeSync(fd, JSON.stringify(row) + "\n");
      } catch {
        /* best-effort; never crash a turn over evidence write failure */
      }
    },
  });

  pi.on("turn_start", () => recorder.onTurnStart());
  pi.on("after_provider_response", (event) => recorder.onProviderResponse(event));
  pi.on("turn_end", (event) => recorder.onTurnEnd(event));
  pi.on("session_shutdown", () => {
    recorder.reset();
    if (ownsFd) {
      try {
        fs.closeSync(fd);
      } catch {
        /* caller owns the fd lifecycle */
      }
      ownsFd = false;
    }
  });
}

export default routeEvidenceExtension;
