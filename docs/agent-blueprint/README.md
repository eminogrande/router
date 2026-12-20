# Agent blueprint

Created: 2026-12-19
Last edited: 2026-12-19

How this project is worked on, and the exact skills and instructions that produce that
way of working. The goal is that a machine with nothing installed can read this folder
and behave the same way.

Copy this folder into a new repository to start with the same working style.

## What is in here

| Path | What it is |
|---|---|
| `AGENTS.md.example` | Example answer style for a new machine. |
| `skills/human-triage-numbered-decisions/SKILL.md` | How every answer is shaped. |
| `skills/file-micro-issues-immediately/SKILL.md` | Capturing side findings without losing the focus. |
| `skills/github-issue-one-at-a-time/SKILL.md` | How one issue is written. |
| `skills/parallel-plan-for-humans/SKILL.md` | How a round of work is planned, dispatched and accepted. |
| `SESSION-2026-12-18.md` | What one real session did, and what it cost. |

## Install on a new machine

1. Copy `AGENTS.md.example` to the agent's own configuration directory as `AGENTS.md`.
2. Copy `skills/*` into the agent's skills directory.
3. Tell the agent to read `AGENTS.md` before the first answer.
4. Point the agent at this folder whenever it starts a new repository.

Nothing else is required. The skills do not depend on any service.

## The way we work

1. No issue, no work. Anything not filed is out of scope.
2. File a micro issue the moment something looks wrong. Mark it unverified. Continue the focus.
3. One issue, one worker, one branch, one worktree.
4. A worker runs the test before the change, which must fail, and after, which must pass.
5. The orchestrator runs the test itself. A worker's claim is not proof.
6. Pin a worker to a named model while the provider pool is unstable.
7. Merge, then release, then deploy. Say in the closing comment whether it is live.
8. Close an issue with the reason, including when the decision changed.

## The answer shape

One numbered list. Each number is either an issue number with its one-line meaning, or a
plain statement of something already done. No labels. Related items merge into one number.
One chosen path, never options. Shortest line that still decides. Silence approves; a reply
naming a number changes only that number.

## What a first-time reader must know

1. The orchestrator never writes code. It dispatches, reviews, merges, releases, deploys.
2. A worker never deploys, merges or pushes.
3. The test is the definition of done, not the agent's opinion.
4. A regression test must fail without the change. Prove it by stashing the source and keeping the test.
5. Every claim in an issue body comes from something read, never from memory.
6. A worker that dies silently is the normal failure. Check by process id and file modification time, not by a text search that can match the checker's own command line.
7. Read the project's own guide before editing it.
8. Secrets never enter a repository, an issue, or a commit message.

## Boundaries

This folder documents how the work is done. It does not change the router, the build, the
tests or the release path.
