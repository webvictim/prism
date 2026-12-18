#!/usr/bin/env python3
"""Tell contributors which release their merged pull request shipped in.

Run by the release workflow once a release is published:

    tools/release-pr-comments.py <tag> [--repo owner/name] [--dry-run]

It lists the commits since the previous release, finds the pull request
each one was merged from, and comments on every one whose author isn't
the repository's owner or a bot, naming the release and how to get it.

- **The range**: a pre-release (a tag with a suffix, v1.0.0-rc.4) counts
  from the previous tag of any kind; a stable release counts from the
  previous stable one, so a pull request that first shipped in a release
  candidate is told again when it reaches a stable release.
- **Only changes users get**: a pull request that touched nothing but
  developer documentation (CLAUDE.md, docs/dev/) is skipped. Those files
  don't reach anyone who upgrades, so "released in" would promise nothing.
  Every other file counts, Markdown included: the README and docs/*.md
  are for users, and the prism-beams SKILL.md is built into the binary.
- **Once per release**: a pull request that already has a comment linking
  this release's page (posted by an earlier run, or by hand) is skipped,
  so a re-run never comments twice.

It needs gh, authenticated (GH_TOKEN), and the tags fetched. --dry-run
prints the comments instead of posting them.
"""
import argparse
import json
import re
import subprocess
import sys


def run(*args):
    return subprocess.run(args, check=True, capture_output=True, text=True).stdout


def gh_api(path, method='GET', fields=None):
    args = ['gh', 'api', '--method', method, path]
    for key, value in (fields or {}).items():
        args += ['-f', f'{key}={value}']
    out = run(*args)
    return json.loads(out) if out.strip() else None


def is_prerelease(tag):
    return '-' in tag


def previous_tag(tag):
    """The tag the release counts from, or None for the first release."""
    args = ['git', 'describe', '--tags', '--abbrev=0', '--match', 'v*']
    if not is_prerelease(tag):
        args += ['--exclude', 'v*-*']
    try:
        return run(*args, f'{tag}^').strip() or None
    except subprocess.CalledProcessError:
        return None


def release_url(repo, tag):
    return f'https://github.com/{repo}/releases/tag/{tag}'


def mentions_release(body, repo, tag):
    """Whether a comment already links this release's page. The link must
    end there, since v1.0.0's page is a prefix of v1.0.0-rc.4's; a full
    stop after it ends a sentence."""
    pattern = re.escape(release_url(repo, tag)) + r'(?![\w-]|\.\w)'
    return re.search(pattern, body or '') is not None


def wants_comment(pr, owner):
    """A merged pull request whose author isn't the owner or a bot."""
    user = pr.get('user') or {}
    return (
        pr.get('merged_at') is not None
        and user.get('type') != 'Bot'
        and (user.get('login') or '').lower() != owner.lower()
    )


# Files a release doesn't deliver to anyone: developer documentation.
DEV_DOCS_FILES = ('CLAUDE.md',)
DEV_DOCS_DIRS = ('docs/dev/',)


def reaches_users(files):
    """Whether a pull request changed anything beyond developer docs. No
    files listed (an empty pull request) counts as reaching nobody."""
    return any(f not in DEV_DOCS_FILES and not f.startswith(DEV_DOCS_DIRS) for f in files)


def pr_files(repo, n):
    """The paths a pull request changed, renames under both names."""
    out = run('gh', 'api', '--paginate', f'repos/{repo}/pulls/{n}/files?per_page=100',
              '--jq', '.[] | .filename, (.previous_filename // empty)')
    return out.split()


def comment_body(repo, tag):
    if is_prerelease(tag):
        how = 'on Homebrew as `prism-rc` (`brew upgrade prism-rc`)'
    else:
        how = 'on Homebrew as `prism` (`brew upgrade prism`) and `prism-rc`'
    return (
        f'Released in [{tag}]({release_url(repo, tag)}), {how}. '
        'Thanks for the contribution!'
    )


def merged_prs(repo, commits):
    """The pull requests the commits were merged from, in order, once each."""
    seen, prs = set(), []
    for sha in commits:
        for pr in gh_api(f'repos/{repo}/commits/{sha}/pulls') or []:
            if pr['number'] not in seen:
                seen.add(pr['number'])
                prs.append(pr)
    return prs


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('tag')
    parser.add_argument('--repo', default=None, help='owner/name (default: gh\'s current repository)')
    parser.add_argument('--dry-run', action='store_true')
    args = parser.parse_args()

    repo = args.repo or run('gh', 'repo', 'view', '--json', 'nameWithOwner', '--jq', '.nameWithOwner').strip()
    owner = repo.split('/')[0]
    base = previous_tag(args.tag)
    rev_range = f'{base}..{args.tag}' if base else args.tag
    commits = run('git', 'rev-list', '--reverse', rev_range).split()
    print(f'{args.tag}: {len(commits)} commit(s) since {base or "the start"}')

    body = comment_body(repo, args.tag)
    for pr in merged_prs(repo, commits):
        n, login = pr['number'], pr['user']['login']
        if not wants_comment(pr, owner):
            continue
        if not reaches_users(pr_files(repo, n)):
            print(f'#{n} ({login}): developer docs only, skipped')
            continue
        existing = gh_api(f'repos/{repo}/issues/{n}/comments?per_page=100') or []
        if any(mentions_release(c.get('body'), repo, args.tag) for c in existing):
            print(f'#{n} ({login}): already says so, skipped')
            continue
        if args.dry_run:
            print(f'#{n} ({login}): would comment: {body}')
            continue
        gh_api(f'repos/{repo}/issues/{n}/comments', method='POST', fields={'body': body})
        print(f'#{n} ({login}): commented')
    return 0


if __name__ == '__main__':
    sys.exit(main())
