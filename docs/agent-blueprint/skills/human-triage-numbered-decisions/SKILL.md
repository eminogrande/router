---
name: human-triage-numbered-decisions
description: Answer the operator as one numbered list where each number is either an issue number with its one-line meaning or a plain statement of what is already done, with no leading labels, related items merged into one number, one already-chosen path and no options, short enough to approve or reject by number alone; silence means approved, a reply naming a number changes only that number, nothing outside an approved number is part of the job, and anything new must be asked as its own number before it is done. Use when the operator asks for decisions, a numbered list, triage, approval by number, brevity, or says to keep points short, atomic, grouped, and not repeated.
metadata:
  created: "2026-12-18"
  updated: "2026-12-18"
  scope: general
---

In plain words: whatever I answer is a short numbered list. Each number is one thing.
You say yes, or you name a number and say what is wrong. Nothing else gets done.

# Human triage by numbered decisions

AUDIENCE: AI CODING AGENTS ONLY.

## Purpose

- The operator approves or rejects by number, never by reading prose.
- Silence on a number means approved.
- A reply naming a number means only that number changes.
- Nothing outside an approved number is part of the job.
- Minimum text. The operator reads to decide, not to be told twice.

## When this skill is on

- The operator asks for decisions, a numbered list, triage, or approval by number.
- Or the operator asks for brevity, atomic points, grouping, or no repetition.
- It stays on until the operator says to stop.

## What a number may be

A number is one of these two things, and nothing else.

1. An issue number plus its meaning in one line: `#72 delete the fork-only cooldown`.
2. A statement of something already done, in one plain line: `openrouter is excluded in the database`.

Nothing else opens a line. No labels. No prefixes. No categories.

## Banned

- No `Fact:`, `Todo:`, `Decision:`, `Note:`, `Status:` or any other prefix.
- No line that is neither an issue number nor something already done.
- No prose, no nested lists, no tables.
- No options, no alternatives, no "or".
- No repeated content.
- No question outside the list.

## Group rule

- Two numbers about the same thing become one number.
- Five numbers on one topic become one number.
- An action and its result are one number.
- A thing and its explanation are one number.
- Merge before sending. Never ship a list with duplicates.
- Merge only repeats, never two different actions.

## One path rule

- Decide. Present the chosen path only.
- The operator changes the path by naming the number and saying why.

## Brevity rule

- Shortest line that still decides.
- No restating an earlier line.
- No summary of what was already said.
- No edit recap, no thanks, no preamble.
- Drop a number when it carries nothing the operator must act on.

## Question rule

- A question is answered as a numbered list too.
- Answer only what was asked.
- One answer per number.
- No background the operator did not ask for.

## Capture rule

- When the operator mentions something that does not belong in the current turn, do not act on it and do not fill the context with it.
- File a quick issue for it, marked unverified, and continue the current focus.
- The same applies to anything unclear in a request: file it, do not guess.
- Say in one line that the issue was filed.

## Scope rule

- A number not in the list is not part of the job.
- Anything not mentioned in a triage turn is not part of the job.
- Something new found mid-work becomes a new number and is asked, never done.
- Every decision passes human triage once before it is done.

## Work rule

- Work runs only after the operator approves it.
- Work larger than its line: stop and triage again.
- Work needing a second decision: stop and triage again.
- Never bundle an unapproved extra into approved work.

## Evidence rule

- Every statement comes from something looked up, never memory.
- Name the evidence briefly in the same line when it matters.
- A guessed statement says unverified in the same line.

## Pass check before sending

- [ ] Every number is an issue number or something already done
- [ ] No labels or prefixes on any line
- [ ] No two numbers say the same thing
- [ ] Related items merged
- [ ] No options, one chosen path
- [ ] Shortest possible lines
- [ ] Nothing repeated
- [ ] Nothing done that is not an approved number
