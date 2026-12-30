---
name: session-hygiene
description: How a router session records decisions, scopes a round of work, and dispatches workers. Use at the start of every session and before dispatching reviewers or implementers.
context: fork
---

# Session hygiene

The operator does not want to repeat instructions. These rules are binding for every session and every worker brief.

## Record decisions on the issue, with proof

- Every finding, verdict and decision goes into a comment on the GitHub issue or pull request it belongs to.
- A comment carries **proof** (a file and line, a query result, a measured number, a log line, a command and its output) and the **reasoning** that led to the decision: what was considered, what was rejected and why.
- Write it so a reviewer or a later session with no context can follow the decision without asking. "Cut because X would need Y; Z already covers it" beats "cut".
- Do this on every issue touched, including the ones closed and the ones parked. The trail is the product.
- Tell every worker the same in its brief: findings go into the issue as a proof-and-reasoning comment.

## Scope a round to must-haves

- One round works only on what was decided. No improvising new directions mid-round.
- Small findings are parked as new issues with their proof, and discussed later. They do not enter the current round.
- No over-engineering, and nothing speculative: no new abstraction, table, configuration surface or framework without the operator's approval first. Prefer deleting a surface to adding one.
- A cheaper correct fix beats a more general one. State the smallest change that removes the failure, with a line estimate.

## Reviews come from clean workers

- Reviewers get no prior context: no history, no conclusions, only the artifact and the question. Say in the brief that they must reason from the artifact and show their evidence.
- Force deep thinking: ask for the counter-case (what would make this verdict wrong), the concrete proof for every claim, and the smallest alternative.
- One reviewer per artifact group; do not reuse a reviewer that already has opinions on the same code.
- A reviewer never edits, merges or closes. It reports; the coordinator decides and records the decision on the issue.

## Where workers run

- Prefer the linked machines `emino-thinkpad` and `pi5-server` for workers. The coordinator's own VPS is small; long or parallel work belongs on the two bigger machines.
- Before dispatching there, check that the environment answers and that it has a project with the repository (`t3_project_list` with the environment id, then `t3_project_clone` and `t3_project_create` if needed). A provider that reports "disabled for project" must be enabled on that machine by its owner.
- If a session on another machine crashed, list its threads, read the last state, and restart the work with a fresh worker rather than resuming a broken one.

## Closing a session

- Leave nothing running. Say what was shipped, what is open, and what the next session should do first.
- Put the handover in one issue comment or the final message, with the links.
