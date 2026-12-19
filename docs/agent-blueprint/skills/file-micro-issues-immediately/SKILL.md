---
name: file-micro-issues-immediately
description: File a micro GitHub issue the moment anything looks like an open question, a potential fault, or a needed change, with only a good title and the evidence already in hand, marked unverified, so nothing is lost while the main focus continues; the issue is verified, triaged and approved later, never during the main focus. Use when a session notices a bug, a risk, a missing test, a gap, a design question, or anything worth remembering, and whenever work is found that is not the current focus.
metadata:
  created: "2026-12-18"
  updated: "2026-12-18"
  scope: general
---

In plain words: if something looks wrong or unclear, write a tiny ticket for it right away,
so it is remembered, and keep going with what you were asked to do.

# File micro issues immediately

AUDIENCE: AI CODING AGENTS ONLY.

## Purpose

- Nothing noticed is lost.
- The main focus is not interrupted.
- Every item waits in one place for triage, verification and approval.

## When this skill is on

- Always, in every session, alongside the current focus.
- It never replaces the focus. It only captures side findings.

## Trigger

File one micro issue when any of these happens:

- A fault, error or wrong result is noticed.
- A request, log or answer looks inconsistent.
- A test, guard or limit is missing.
- A design question has no answer yet.
- A dependency, risk or blocker is spotted.
- A to-do is discovered that is not the current task.

## Shape

Keep it to a title and four short lines.

```
Title: <the thing that is wrong, one line>

Unverified.
What: <one line>
Where: <file, service or log>
Evidence: <count, message or output already seen>
Next: <what would verify it>
```

- Title carries the whole claim. It must read as a defect, not a topic.
- Mark `Unverified.` in the first line. Nothing pretends to be proven.
- Evidence is only what was already seen. Never invent a count.
- One issue per item. Two items, two issues.
- No steps, no solution, no plan. Verification comes later.

## Rules

- File before continuing. A remembered item is worth more than a polished one.
- Spend under a minute per issue.
- Search open and closed issues for the same claim first; link instead of duplicating.
- Use the repository's existing labels only.
- No company, customer or organisation names in a public repository.
- No hostnames, IPs, tokens, keys or secrets in the body.
- Never claim a fix, a cause or an owner when unverified.
- Never file from memory. File from something read.

## Later

- Verification, triage, sizing and approval happen in a triage turn.
- A micro issue that turns out wrong is closed with one line on why.
- A micro issue that turns out big is split then, not now.

## Pass check before filing

- [ ] Title reads as a defect
- [ ] Marked Unverified
- [ ] One item only
- [ ] Evidence is something already seen
- [ ] Duplicate searched
- [ ] No secrets, hostnames or company names