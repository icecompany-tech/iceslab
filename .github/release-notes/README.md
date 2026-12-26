# Release headers

A file named after the tag (`v0.3.0.md`, `v0.3.0-rc.1.md`) is put at the top of
that GitHub release, above the generated change list and the image block. It is
the part a person writes: what the release is about, what breaks, how to update
the panel and the node agents.

No file for a tag: the release goes out with the generated list alone.

The release is built from the tagged commit, so the file is committed before
the tag is pushed. A later edit on a branch does not reach a release that
already exists: change that one by hand on GitHub.

## Release format for the Go panel

Use [v0.4.0-rc.1](v0.4.0-rc.1.md) as the template. Start with
`<!-- curated -->` on the first line to replace the generated commit list
with a reviewed summary. The script still adds the container images,
agent downloads and verification commands.

1. Lead with the change users will notice. State who can upgrade safely.
2. Link to installation and issue reporting. Put the Russian translation
   in a single `<details>` section headed `На русском`.
3. Use **What changed** and **Fixed** for user-visible changes. Link issues
   only when the release includes the fix.
4. Under **Upgrading**, distinguish fresh installs, upgrades, node agents
   and database recovery. Name the versions each command supports.
5. Keep **Known limitations** visible. End with **Changes since vX.Y.Z**
   and a comparison link to the last stable release.

Omit empty sections. Run `node --test .github/scripts/release-notes.test.mjs`
before tagging. Check the exact image names, the pre-release flag and
the previous stable version.

Future Go releases list four images: `iceslab-backend`, `iceslab-frontend`,
`iceslab-sub` and `iceslab-node`. The historical `v0.3.x` and
`v0.4.0-rc.1` image blocks are compatibility output and must remain unchanged.
