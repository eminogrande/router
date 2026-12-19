---
name: parallel-plan-for-humans
description: Plan and run one round of up to five independent tasks in plain terminal text, each with Problem, Solution, lettered steps, Goal and a Test the orchestrator runs itself. The strongest model orchestrates, dispatches one model per task, re-dispatches until the Test passes, then commits, updates changelog and README, releases, deploys and hands over. Use when the user asks for a plan, next steps, or to run a round.
metadata:
  created: "2026-12-17"
  updated: "2026-12-17"
  scope: general
---

# Round plan for humans

AUDIENCE: AI CODING AGENTS ONLY.

## Purpose

- Goals well defined
- Shared understanding of what to do and not do
- Sharp, easy to review, easy to approve
- Little text; the operator finds long text hard to consume

## Roles

- Orchestrator: the strongest model available. It briefs, dispatches, runs every Test itself, accepts or sends the task back, and closes the round. It does not do the task work.
- Orchestrator sentence: I will orchestrate N agents, with N goals, and test it. The orchestrator says it before dispatching, and only when the round is a swarm.
- Worker: one model per task, chosen for the task. It does the steps and reports. It never touches another task's files.

## Plan shape

```
I will orchestrate N agents, with N goals, and test it.

1. <short title>

Problem: <what fails today>
Solution: <what we do about it>

a) <one step>
b) <one step>

Goal: <the outcome>
Test: <where it runs, the action, then pass if the condition>

------------------------------------------------

2. <short title>
```

## Plan rules

1. No fixed number of tasks. One to five, as many as are truly ready. Small is good; one task is a valid round.
2. The top line is the orchestrator sentence. No other header, no closing lines.
3. Every task has: title, Problem, Solution, lettered steps, Goal, Test.
4. One thing per step. Never bundle two actions into one step.
5. Each step is a simple English sentence of about 10 words.
6. Steps are lettered a) b) c), in the order the worker does them.
7. Goal states the outcome, not the activity.
8. Brevity is a feature. Cut filler words. Every line must still carry enough context for any model or human.
9. Plain text, flush left. No Markdown, no bold, no bullets, no emoji, no tables, no boxes, no code fences.
10. Separator line between tasks.
11. Do not repeat a word or a label. Every line says something new.
12. The plan is final. Ask only when something is genuinely unclear, one question in chat.
13. One worker per task. Tasks never share a file, setting or server path.
14. No dependencies between tasks. Dependent work waits for the next round.
15. Plain English, everyday names. No paths, commands, function names or code.
16. The system decides; nothing is hardcoded. Models, providers and keys are chosen by availability.
17. Any failure, refusal or missing credit is a reason to switch. Give up only when nothing can answer.
18. A skip lasts for the current request only, never for later requests, unless the task says otherwise.
19. Look up what the environment can answer. Never ask about facts.
20. Money leaves only where the task steps say so.
21. Do not execute until the operator approves.
22. On numbered feedback (`1 abc`), change only that task. Show the whole plan again.

## Test rules

1. A goal only works with a good test. Keep it as short as possible.
2. Test names where it runs, the action, and the pass condition; about 10 words.
3. Any model can run it with no session context. If a model must guess, the Test is not clear enough.
4. Test is an observable result, not an activity.
5. A task that changes production has two parts: a code test first, then one live check.
6. The worker runs the Test before starting; it must show the problem.
7. The worker runs the Test after finishing; it must pass.
8. The orchestrator runs the Test itself at acceptance. A worker's claim is not proof.
9. A Test that cannot be run means the task is not done.

## Round lifecycle

After the operator approves:

1. Save the plan as Markdown in the project repo, under `docs/plans/YYYY-MM-DD-<slug>.md`, with the exact check commands under each Test. The chat plan stays short; the file carries the commands.
2. Say the orchestrator sentence. Dispatch one worker per task, each in its own branch or worktree when the repo is shared.
3. Each worker runs the Test before, does the steps, runs the Test after, and reports both outputs.
4. The orchestrator reads the diff and runs the Test itself.
5. On pass: accept. On fail: send back with the output. After two failures by the same model, use another model.
6. After three failed attempts on one task, stop and report the blocker.
7. When every Test passed: commit with plan and result, update the changelog, update the README if it changed.
8. Release and deploy through the repo's own release path. Confirm the running version.
9. Re-run the live checks after deploy.
10. Write the handover and give the operator the link to test.

## Handover

- Collect everything noticed that was not part of the plan: bugs, dead code, missing tests, risks, ideas.
- Write it into the plan file under Handover, one line per item.
- Then ask one question: a new session with the handover, or GitHub issues made from it.
- For issues: check for duplicates first, create them, link them in the handover.

## Pass/fail check before showing a plan

- [ ] 5 or fewer tasks, the orchestrator sentence on top, no closing lines
- [ ] Every task has Problem, Solution, steps, Goal, Test
- [ ] One action per step, about 10 words, lettered
- [ ] No Markdown, bold, bullets, emoji, boxes or code fences
- [ ] Separator lines between tasks
- [ ] No hardcoded model, provider or key names
- [ ] No task depends on another
- [ ] Every Test says where, what to do, and pass if

## Pass/fail check before closing a round

- [ ] Plan saved in the repo with exact check commands
- [ ] Orchestrator ran every Test itself
- [ ] Results appended to the plan file
- [ ] Commit carries plan and result
- [ ] Changelog updated
- [ ] README updated if it changed
- [ ] Live release made, running version confirmed
- [ ] Live checks re-run after deploy
- [ ] Handover written
