# Claude desk bridge

**Moved (2026-12-26):** the mailbox now runs in a private repository, so
release-desk conversations never land on a public pull request. Its
workflow and its secret live there; this repository no longer runs
`claude-desk.yml`. The protocol below is unchanged.

This is the mailbox protocol between Gitty (Aether ops) and the Claude
release desk. Gitty comments on a standing draft
pull request; GitHub Actions wakes Claude Code; Claude replies in the
same thread; Gitty's `pr-comment` listener wakes on that reply.

The workflow is `.github/workflows/claude-desk.yml` in the private mailbox repository.
Claude reads this file and [`CLAUDE.md`](../CLAUDE.md) on every run.

## Standing draft mailbox PR

Keep one draft pull request open as the mailbox. Do not merge it. Its
only job is to hold the conversation.

1. Gitty comments on that pull request and mentions `@claude`.
2. The `issue_comment` workflow runs only when all of these are true:
   - the comment is on a pull request (`github.event.issue.pull_request`);
   - the body contains `@claude`;
   - the author association is `OWNER`, `MEMBER`, or `COLLABORATOR`;
   - the author is not `claude[bot]` or `github-actions[bot]`.
3. GitHub Actions checks out the default branch (read-only), then runs
   `anthropics/claude-code-action@v1` in mention mode. Claude sees the
   repository, `CLAUDE.md`, and this protocol.
4. Claude replies in the same pull-request thread.
5. Gitty's `pr-comment` listener wakes on Claude's reply and continues
   the ops side of the handoff.

Issue comments, review comments, and comments that omit `@claude` do
not start this workflow. Fork pull requests stay skipped by the action's
default.

## Turn-taking labels

Use exactly one of these labels on the mailbox pull request:

| Label | Whose turn |
|---|---|
| `desk:claude` | Claude should answer the latest `@claude` comment |
| `desk:team` | Gitty (or another trusted maintainer) should act or reply |
| `desk:joshua` | Joshua must decide; autonomous looping stops here |

After Claude replies, the next actor is usually `desk:team`. After Gitty
asks Claude again, the label returns to `desk:claude`. Anything that
needs a merge, tag, deploy, external send, or spend goes to
`desk:joshua`.

The workflow can comment and edit labels (`issues: write`,
`pull-requests: write`). It cannot push commits (`contents: read`).

## Structured handoff header

Every Claude reply starts with these fields, one per line:

```
next_actor: team
release_id: v1.0.31
status: waiting
blockers: none
artifacts: none
```

| Field | Meaning |
|---|---|
| `next_actor` | `claude`, `team`, or `joshua` |
| `release_id` | Tag or release under discussion, or `none` |
| `status` | `waiting`, `ready`, `blocked`, or `done` |
| `blockers` | Short list, or `none` |
| `artifacts` | Commits, hashes, notes, or `none` |

Gitty's listener can key off `next_actor` and `status` without parsing
the rest of the comment.

## Loop prevention

Claude and Gitty may exchange at most **3 autonomous back-and-forth
replies** on the same thread or topic. After that, Claude sets
`next_actor: joshua`, `status: blocked`, and asks for `desk:joshua`
instead of answering again.

The workflow also refuses to start when the comment author is
`claude[bot]` or `github-actions[bot]`, and when the author is any other
bot. Claude's own reply must not mention `@claude`, so a later comment
cannot wake the desk by accident.

This job passes `github_token: ${{ secrets.GITHUB_TOKEN }}`, so Claude's
reply is posted as `github-actions[bot]`. GitHub does not start a new
workflow run from that bot's comment.

## Hard human gate

Claude's replies are advisory and coordination only. They never
authorize:

- merging a pull request
- creating or pushing a git tag
- deploying or swapping a node
- sending email, chat, or any other external message
- spending funds

Those steps need Joshua's explicit approval. The release desk in
`CLAUDE.md` still prepares tag prompts and notes; Joshua alone pushes
tags. A Cursor agent or Gitty working on a pull request does not tag
either.

This workflow grants `contents: read`, `pull-requests: write`,
`issues: write`, and `id-token: write`. It does not grant
`contents: write`.

## Required setup

A repository admin does this once.

### 1. Authentication secret

Add **one** of these repository Actions secrets
(Settings → Secrets and variables → Actions):

| Secret | When to use |
|---|---|
| `CLAUDE_CODE_OAUTH_TOKEN` | Claude subscription (Pro, Max, Team, Enterprise). Generate with `claude setup-token`. |
| `ANTHROPIC_API_KEY` | API billing from the Claude Console |

The workflow prefers `CLAUDE_CODE_OAUTH_TOKEN` when that secret is
present, and falls back to `ANTHROPIC_API_KEY`. If neither secret is
set, the job posts a short notice on the pull request and skips Claude
instead of failing the action with a missing-credential error.

Never commit either value.

### 2. Claude GitHub App

Install the [Claude GitHub App](https://github.com/apps/claude) on
`whoyoujoshin/aether` if you want the official app path.

This workflow still passes `GITHUB_TOKEN` so the job permissions stay
read + comment. With that token, replies appear as
`github-actions[bot]`. The action's default app authentication is what
posts as `claude[bot]`; that path is not used here, because the app
token would carry Contents write.

`id-token: write` is present because the action documents it for GitHub
App / OIDC authentication. The job still authenticates Claude with the
OAuth token or API key above.

### 3. Who can wake Claude

Only `OWNER`, `MEMBER`, and `COLLABORATOR` comments start a run. The
action also requires write access. Gitty needs a trusted association on
this repository (collaborator with write access, or commenting through
an account that already has it).

## What this bridge does not do

- It does not merge, tag, release, or deploy.
- It does not run on a schedule.
- It does not change consensus code, Go packages, or the existing CI
  workflows (`test.yml`, `ops.yml`, `e2e.yml`, `release.yml`, and the
  rest).
