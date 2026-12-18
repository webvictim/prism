#!/usr/bin/env python3
"""Tests for tools/release-pr-comments.py.

Run: python3 tools/release_pr_comments_test.py

Loaded by path, since the script's filename is hyphenated.
"""
import importlib.util
import pathlib
import unittest

_HERE = pathlib.Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location('release_pr_comments', _HERE / 'release-pr-comments.py')
rpc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(rpc)

REPO = 'webvictim/prism'


def pr(login, kind='User', merged=True):
    return {'user': {'login': login, 'type': kind}, 'merged_at': '2026-12-07T00:00:00Z' if merged else None}


class WantsCommentTest(unittest.TestCase):
    def test_contributor_gets_one(self):
        self.assertTrue(rpc.wants_comment(pr('ibeckermayer'), 'webvictim'))

    def test_owner_gets_none_in_any_case(self):
        self.assertFalse(rpc.wants_comment(pr('WebVictim'), 'webvictim'))

    def test_bot_gets_none(self):
        self.assertFalse(rpc.wants_comment(pr('dependabot[bot]', kind='Bot'), 'webvictim'))

    def test_unmerged_gets_none(self):
        self.assertFalse(rpc.wants_comment(pr('ibeckermayer', merged=False), 'webvictim'))


class ReachesUsersTest(unittest.TestCase):
    def test_developer_docs_only_reach_nobody(self):
        # #42: CLAUDE.md alone, commented on as "released in v1.1.0".
        self.assertFalse(rpc.reaches_users(['CLAUDE.md']))
        self.assertFalse(rpc.reaches_users(['CLAUDE.md', 'docs/dev/gateway.md']))

    def test_code_reaches_users(self):
        self.assertTrue(rpc.reaches_users(['CLAUDE.md', 'cmd/prism/doctor.go']))

    def test_user_docs_reach_users(self):
        self.assertTrue(rpc.reaches_users(['README.md']))
        self.assertTrue(rpc.reaches_users(['docs/moving-to-central.md']))

    def test_the_embedded_skill_reaches_users(self):
        self.assertTrue(rpc.reaches_users(['cmd/prism/skill/prism-beams/SKILL.md']))

    def test_a_lookalike_path_is_not_developer_docs(self):
        self.assertTrue(rpc.reaches_users(['docs/developer.md']))
        self.assertTrue(rpc.reaches_users(['cmd/CLAUDE.md']))

    def test_no_files_reach_nobody(self):
        self.assertFalse(rpc.reaches_users([]))


class MentionsReleaseTest(unittest.TestCase):
    def test_link_to_this_release(self):
        body = 'Released in [v1.0.0-rc.4](https://github.com/webvictim/prism/releases/tag/v1.0.0-rc.4), on Homebrew'
        self.assertTrue(rpc.mentions_release(body, REPO, 'v1.0.0-rc.4'))

    def test_a_release_candidate_is_not_the_stable_release(self):
        body = 'Released in https://github.com/webvictim/prism/releases/tag/v1.0.0-rc.4.'
        self.assertFalse(rpc.mentions_release(body, REPO, 'v1.0.0'))

    def test_a_later_candidate_is_not_this_one(self):
        body = 'https://github.com/webvictim/prism/releases/tag/v1.0.0-rc.40'
        self.assertFalse(rpc.mentions_release(body, REPO, 'v1.0.0-rc.4'))

    def test_link_at_the_end_of_a_sentence(self):
        body = 'See https://github.com/webvictim/prism/releases/tag/v1.0.0.'
        self.assertTrue(rpc.mentions_release(body, REPO, 'v1.0.0'))

    def test_empty_body(self):
        self.assertFalse(rpc.mentions_release(None, REPO, 'v1.0.0'))


class CommentBodyTest(unittest.TestCase):
    def test_prerelease_points_at_prism_rc(self):
        body = rpc.comment_body(REPO, 'v1.0.0-rc.4')
        self.assertIn('brew upgrade prism-rc', body)
        self.assertTrue(rpc.mentions_release(body, REPO, 'v1.0.0-rc.4'))

    def test_stable_points_at_prism(self):
        body = rpc.comment_body(REPO, 'v1.0.0')
        self.assertIn('brew upgrade prism`', body)
        self.assertTrue(rpc.mentions_release(body, REPO, 'v1.0.0'))
        self.assertFalse(rpc.mentions_release(body, REPO, 'v1.0.0-rc.4'))


if __name__ == '__main__':
    unittest.main()
