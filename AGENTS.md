# IceSLab repository instructions

Start with `git worktree list` and `git status --short --branch`. Use the
worktree for the requested branch. Preserve existing edits and local artifacts.

Read [CONTRIBUTING.md](CONTRIBUTING.md) and the
[engineering standard](CONTRIBUTING.ru.md) before editing. Follow the package
configuration and check the relevant jobs in [CI](.github/workflows/ci.yml).

- Keep the change with the module that owns the behavior. Explain non-obvious
  constraints in English comments. Update the source and generated outputs together.
- Cover the intended behavior and a refusal or regression case. Use isolated
  stores for integration tests. For access changes, trace the operator action
  through subscription delivery to actual node admission or revocation.
- Report the branch, revision, commands, observed results and unverified paths.
  Distinguish skipped tests, mock checks, CI and live verification. Redact secrets
  and customer data.
- When asked to commit, split independent concerns into reviewable commits in
  dependency order. Keep coupled changes together. Review the staged diff and
  run `git diff --cached --check` for each commit. Use an English subject. For nontrivial
  changes, explain the affected module, reason, behavior and verification in the body.
- Get explicit approval before rewriting published history. Preserve the old tip,
  use an exact lease and stop if the remote moved.
