---
name: github-issue-one-at-a-time
description: Turn one piece of needed work into one small, self-contained GitHub issue a planner can later pick and dispatch, drafting and checking duplicates in chat before anything is created, then creating and linking it on approval. Use when the user asks for an issue, a ticket, a bug report, a feature request, or to break work into issues one at a time.
metadata:
  created: "2026-12-17"
  updated: "2026-12-17"
  scope: general
---

# One GitHub issue at a time

AUDIENCE: AI CODING AGENTS ONLY.

## Purpose

- One issue holds one deliverable a single worker can finish alone.
- A planner can pick any issue without asking the author anything.
- The operator reads one draft, says yes or no, and gets a link.

## Roles

- Author: the agent drafting. It reads the repo, writes one draft, checks duplicates, creates only on approval.
- Operator: the human. Approves, corrects or rejects one draft at a time.

## Issue shape

```
Title: <verb> <thing> so <outcome>

Problem
<what fails today, with the evidence found>

Solution
<the outcome once the issue is done, one or two sentences>

Steps
a) <one step>
b) <one step>

Test
<where it runs, the action, then pass if the condition>

Boundaries
<what this issue must not touch>
```

## Draft rules

1. One issue per request. Never a list of issues; a second deliverable gets its own request.
2. Read the code and repo state first. Every claim in Problem comes from something looked up.
3. Title starts with a verb and names the outcome in plain words.
4. Steps follow the order a worker does them, about ten words each, one action per step.
5. Five steps or fewer. More means the issue is too big; ask the operator where to split.
6. Test names where, what and the pass condition. Any model can run it with no chat context.
7. A task that changes production states two tests: a local one first, then one live check.
8. Boundaries name the files, services or keys a worker must leave alone.
9. Plain English, everyday names. No code, commands or paths outside Boundaries and Test.
10. Money, new credentials or live customer contact appear in the title as a flag the operator must clear.
11. Show the draft in chat first. Nothing is created before the operator says yes.
12. On numbered feedback, change only that line and show the draft again.

## Prototype mode

When the operator says this is a prototype, a proof of concept, or an MVP:

- The operator is the only user. There are no other users, no customers, no live data.
- Never write a step that preserves the old behaviour, keeps a fallback, migrates data,
  backs up a key, or keeps a deprecated path working. There is nothing to protect.
- Boundaries must not forbid changing key names, domains, formats or paths. In a prototype
  changing them is normal and cheap.
- Do not add limits, caps, rate rules or production hardening to a prototype issue.
- Do not create a "migration", "sweep", "cleanup of legacy" or "backwards compatibility" issue.
- The issue may break things until the operator approves it for production.
- If unsure whether something is needed, leave it out and let the operator decide.

## Duplicate check

1. Search the repo's open and closed issues by the draft's main nouns.
2. An open match gets linked in chat with one line on how the draft differs; the operator chooses.
3. A closed match is mentioned only when the draft reopens it.

## Create

1. Write the body exactly as approved.
2. Create the issue with the repo's own CLI, on the approved repository.
3. Apply the repo's existing labels when they clearly fit; never invent new ones.
4. Answer with the issue link and its number in one line.
5. Then ask once whether the next piece of work is ready.

## Pass/fail check before showing a draft

- [ ] One deliverable, one worker, finishable alone
- [ ] Title is a verb plus outcome
- [ ] Problem carries looked-up evidence
- [ ] Five or fewer lettered steps
- [ ] Test says where, what to do, and pass if
- [ ] Boundaries present
- [ ] Duplicates searched
- [ ] Spend, credentials or customer contact flagged
- [ ] In prototype mode: no fallback, backup, migration or compatibility step
