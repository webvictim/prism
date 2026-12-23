# Releasing

Cutting a release, its changelog, the Homebrew tap, and contributor comments.

## Releasing

Releases are cut by pushing a lightweight `vX.Y.Z` tag; the GitHub Actions
workflow (`.github/workflows/release.yml`) runs the tests, builds the five
platform binaries and publishes the release. There is no version constant to
bump — `main.version` comes from `-ldflags`.

Every release gets a **public-facing changelog entry**, written for users
rather than paraphrased from commit subjects:

1. Add the version's section to the top of `CHANGELOG.md` (newest first,
   Added / Changed / Fixed, plus its compare link at the bottom). Describe
   user-visible impact and the symptom a fix cures; note when an entry
   supersedes an earlier one.
2. Tag and push, then set the GitHub release body to that section —
   `gh release edit vX.Y.Z --notes-file <file>`. Don't leave releases with
   only the auto-generated compare link.

   **Unwrap first.** `CHANGELOG.md` is hard-wrapped to ~80 columns to match
   the repo's other docs, but a release body is free text and those breaks
   read badly there. Pipe the section through `tools/unwrap-md.py`, which
   collapses each bullet or paragraph onto one line while leaving headings,
   list structure, fenced code blocks and indented sub-paragraphs alone.
   Release bodies must not be hard-wrapped.

   That script has its own tests — `python3 tools/unwrap_md_test.py`, also run
   by the release workflow. They cover the real `CHANGELOG.md` sections, so run
   them after changing the script: a subtle break there silently mangles a
   release body, which is how a paragraph following a bullet list once got
   swallowed into the last bullet.
   **Pre-releases** are tags with a suffix (`v1.0.0-beta.2`): the workflow
   marks them pre-release and never latest, uploading to a draft first
   because the repo's releases are immutable once published (v1.0.0-beta.1
   was published empty that way, and its tag can't be reused). Their CHANGELOG section is
   titled with the full tag, and in step 3 they update `prism-rc` only.
3. Update the homebrew-tap repo: `url`, `sha256` of
   `https://github.com/webvictim/prism/archive/refs/tags/vX.Y.Z.tar.gz`, and
   the `caveats` summary. Commit as `prism X.Y.Z: <summary>`.
   - **`caveats` covers the current minor version only.** A patch release
     adds its "New in X.Y.Z" paragraph above those of the earlier releases
     in the same minor (1.2.4 lists 1.2.4 back to 1.2). A minor or major
     release starts again with just its own changes.
   - **`Formula/prism-rc.rb` gets every release**, stable ones included,
     so it is never behind `prism`: it is the channel for anyone who
     doesn't mind the bleeding edge, and testers can stay on it. It
     `conflicts_with "prism"`, so trying it is `brew unlink prism && brew
     install webvictim/tap/prism-rc && prism down && prism up`, and going
     back is `brew uninstall prism-rc && brew link prism && prism down &&
     prism up`. The `down && up` is needed once per switch, because the
     service definition records `opt/prism-rc/bin/prism`; after that, a
     `brew upgrade` brings each new release and the daemon restarts into
     it by itself.
   - **`Formula/prism.rb` gets stable releases only.**
4. **Contributors are told which release has their change**, by the
   release workflow's `comment-prs` job (`tools/release-pr-comments.py`)
   once the release is published: every merged pull request in the
   release whose author isn't the owner or a bot gets a comment from
   `github-actions[bot]` naming the version and the `brew upgrade` that
   brings it. A pull request that changed only developer docs
   (`CLAUDE.md`, `docs/dev/`) is skipped, since nothing it changed
   reaches anyone who upgrades; every other file counts, Markdown
   included (the README, `docs/*.md`, and the prism-beams `SKILL.md`,
   which is built into the binary). A pre-release counts from the previous tag, a stable release
   from the previous stable one, so a change that shipped in an rc is
   announced again when it reaches stable. A pull request with a comment
   already linking that release's page is skipped, so a re-run, or a
   comment posted by hand, gets no duplicate.
   Check the job's log after a release; `--dry-run` shows what it would
   post for any tag. The job is its own workflow (`release-comments.yml`),
   so it can be re-run without the release:
   `gh workflow run release-comments.yml -f tag=vX.Y.Z [-f dry_run=true]`.
   It runs the script from the workflow's commit, not the tag, so it works
   for releases older than the script. (Re-running Release itself fails:
   its release already exists, and published releases are immutable.)
